package plan_test

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/value"
)

func typedPostgres(t *testing.T, change func(*catalog.Object)) (catalog.Inventory, config.Config, profile.Report) {
	t.Helper()
	basic, c, r := basicPostgres(t, nil)
	o := &basic.Objects[0]
	if change != nil {
		change(o)
	}
	for i := range o.Columns {
		col := &o.Columns[i]
		mod := -1
		if col.Type == "numeric" && col.Precision > 0 {
			mod = 4 + (col.Precision << 16) + (col.Scale & 2047)
		}
		if col.Type == "character varying" && col.MaxBytes > 0 {
			mod = 4 + col.MaxBytes/4
		}
		col.Postgres = &catalog.PostgresType{Family: "builtin", Modifier: mod}
	}
	inv, err := catalog.SealPostgres(basic.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	c.Policy.NoStableKey = "table_spool"
	return inv, c, r
}

func TestPostgresTypedContract(t *testing.T) {
	inv, c, r := typedPostgres(t, nil)
	p, err := plan.Build(inv, c, r)
	if err != nil || !p.Executable || !plan.KingbaseTypesVerified(r) || p.CanonicalVersion() != value.PostgresVersion ||
		p.Rules != plan.KingbaseTypesRules || p.FormatVersion != plan.PostgresVersion || p.Publish(filepath.Join(t.TempDir(), "typed")) != nil {
		t.Fatal(err, p.Target.Missing)
	}
	for _, setting := range []string{"date_style", "ora_input_emptystr_isnull"} {
		bad := r
		bad.Profile.Environment.Settings = maps.Clone(r.Profile.Environment.Settings)
		delete(bad.Profile.Environment.Settings, setting)
		draft, err := plan.Build(inv, c, bad)
		if err != nil || draft.Executable || plan.KingbaseTypesVerified(bad) {
			t.Fatal("missing environment", setting, err)
		}
	}
	for _, key := range []string{"kingbase_types_v2", "empty_string", "exact_decimal", "max_decimal_precision"} {
		bad := r
		bad.Evidence.Observations = maps.Clone(r.Evidence.Observations)
		delete(bad.Evidence.Observations, key)
		draft, err := plan.Build(inv, c, bad)
		if err != nil || draft.Executable || !slices.Contains(draft.Target.Missing, key) || plan.KingbaseTypesVerified(bad) {
			t.Fatal("missing observation", key, err)
		}
	}
	bad := r
	bad.Profile.Capabilities = maps.Clone(r.Profile.Capabilities)
	cap := bad.Profile.Capabilities["max_decimal_precision"]
	cap.VerifiedCount = 999
	bad.Profile.Capabilities["max_decimal_precision"] = cap
	if draft, err := plan.Build(inv, c, bad); err != nil || draft.Executable || plan.KingbaseTypesVerified(bad) {
		t.Fatal("insufficient target precision")
	}
	p.Objects[0].Mappings[0].Encoding = value.Version
	p.PlanHash, _ = p.Hash()
	if _, err := p.Embedded(p.PlanHash); err == nil {
		t.Fatal("accepted v2 column in v3 projection")
	}
}

func TestPostgresNumericRemapApproval(t *testing.T) {
	for _, test := range []struct {
		p, s int
		ddl  string
	}{
		{5, -2, "NUMERIC(7,0)"}, {3, 6, "NUMERIC(6,6)"}, {1000, -1000, "NUMERIC"},
	} {
		inv, c, r := typedPostgres(t, func(o *catalog.Object) { o.Columns[3].Precision, o.Columns[3].Scale = test.p, test.s })
		c.Policy.StructureApprovals = []config.StructureApproval{{ObjectID: inv.Objects[0].StableID, Column: 4, Action: "remap_numeric", Approval: config.Approval{Ref: "pg-26"}}}
		draft, err := plan.Build(inv, c, r)
		if err != nil || draft.Executable || draft.Objects[0].Decision != plan.OverrideRequired || len(draft.Objects[0].Changes) != 1 {
			t.Fatal("missing approval", err)
		}
		ch := draft.Objects[0].Changes[0]
		if ch.Hash == "" || ch.Approved || !draft.Objects[0].BehaviorChanged {
			t.Fatal(ch)
		}
		c.Policy.StructureApprovals[0].Hash = ch.Hash
		p, err := plan.Build(inv, c, r)
		if err != nil || !p.Executable || p.Objects[0].Mappings[3].Target != test.ddl ||
			!strings.Contains(p.Objects[0].InsertSQL(), "$4::"+strings.ToLower(test.ddl)+")") {
			t.Fatal("wrong mapping", err)
		}
		if _, err := p.Embedded(p.PlanHash); err != nil {
			t.Fatal(err)
		}
		c.Target.Namespace = "other"
		if q, err := plan.Build(inv, c, r); err != nil || q.Executable || q.Objects[0].Changes[0].Hash == ch.Hash {
			t.Fatal("reused approval across target change")
		}
	}
}

func TestPostgresHeapAndLargeObjectGates(t *testing.T) {
	inv, c, r := typedPostgres(t, func(o *catalog.Object) { o.PrimaryKey = nil })
	p, err := plan.Build(inv, c, r)
	if err != nil || !p.Executable || !p.Objects[0].Spool || p.Chunking.Strategy != "per_table" {
		t.Fatal("table spool", err)
	}
	if ddl, err := p.DDL(); err != nil || strings.Contains(string(ddl), "PRIMARY KEY") {
		t.Fatal("synthesized key", err)
	}
	c.Policy.NoStableKey = "table_generation"
	if blocked, err := plan.Build(inv, c, r); err != nil || blocked.Executable {
		t.Fatal("unapproved load path")
	}
	c.Policy.NoStableKey = "table_spool"
	inv.Discovery.LargeObjects = []catalog.PostgresLargeObject{{OID: 42}}
	inv, err = catalog.SealPostgres(inv.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := plan.Build(inv, c, r)
	if err != nil || blocked.Executable || !slices.Contains(blocked.Blockers, "large_object_content_mapping_required") {
		t.Fatal("missed independent large object", err)
	}
}
