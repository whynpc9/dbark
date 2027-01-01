package plan_test

import (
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

func TestDeclaredRangeAndApproval(t *testing.T) {
	o := basicTable("events")
	o.Columns = append(o.Columns,
		catalog.Column{Ordinal: 2, Name: "when", Type: "time", Scale: 7},
		catalog.Column{Ordinal: 3, Name: "offset", Type: "datetimeoffset", Scale: 7},
		catalog.Column{Ordinal: 4, Name: "id_bytes", Type: "uniqueidentifier", MaxBytes: 16},
		catalog.Column{Ordinal: 5, Name: "rv", Type: "timestamp", MaxBytes: 8},
		catalog.Column{Ordinal: 6, Name: "price", Type: "money", Precision: 19, Scale: 4},
		catalog.Column{Ordinal: 7, Name: "fp", Type: "real", Precision: 24},
		catalog.Column{Ordinal: 8, Name: "raw", Type: "varbinary", MaxBytes: 16})
	objects := []catalog.Object{o}
	p := build(t, objects, nil)
	e := p.Objects[0]
	if p.Executable || e.Decision != plan.OverrideRequired || len(e.TypeApprovalHash) != 64 || !e.BehaviorChanged ||
		len(e.Mappings) != len(o.Columns) || !e.Mappings[1].Narrowing || !e.Mappings[2].Narrowing ||
		e.Mappings[2].Target != "TIMESTAMP(7) WITH TIME ZONE" || e.Mappings[4].Target != "BINARY(8)" ||
		e.Mappings[5].Target != "DECIMAL(19,4)" || e.Mappings[6].Target != "DOUBLE PRECISION" {
		t.Fatal("missing structural decision")
	}
	if ddl, err := p.DDL(); err != nil || len(ddl) > 0 {
		t.Fatal("unapproved DDL")
	}
	for i, m := range e.Mappings {
		if m.Rules != plan.Rules || m.Encoding != value.Version || m.Column != i+1 ||
			m.Read == "" || m.Bind == "" || m.Preflight == "" || m.Canonical.Kind == "" || m.LossPolicy != "exact_only" {
			t.Errorf("incomplete rule for %s", m.Source)
		}
	}
	approve := func(c *config.Config, _ *profile.Report) { c.Policy.TypeApprovals = []string{e.TypeApprovalHash} }
	q := build(t, objects, approve)
	ddl, err := q.DDL()
	if err != nil || !q.Executable || q.PlanHash == p.PlanHash || q.Objects[0].TypeApprovalHash != e.TypeApprovalHash ||
		!q.Objects[0].Mappings[1].Narrowing || !strings.Contains(string(ddl), `"when" TIME(6) NOT NULL`) {
		t.Fatal("approval did not preserve structural warning")
	}
	dir := filepath.Join(t.TempDir(), "approved")
	if err := q.Publish(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Read(filepath.Join(dir, "plan.json"), q.PlanHash); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"core_types_v2", "binary", "empty_binary", "uuid", "datetime_offset", "local_timestamp"} {
		unverified := build(t, objects, func(c *config.Config, r *profile.Report) {
			approve(c, r)
			delete(r.Evidence.Observations, key)
		})
		if unverified.Executable || !slices.Contains(unverified.Target.Missing, key) ||
			unverified.Objects[0].Decision != plan.Unverified {
			t.Error("missing evidence", key)
		}
	}
	for _, mutate := range []func(*config.Config, *profile.Report){
		func(c *config.Config, r *profile.Report) { c.Target.Namespace = "NEW" },
		func(c *config.Config, r *profile.Report) { r.Profile.ID = "OTHER" },
		func(c *config.Config, r *profile.Report) { r.Profile.Environment.Settings["time_mode"] = "0" },
	} {
		if build(t, objects, func(c *config.Config, r *profile.Report) { approve(c, r); mutate(c, r) }).Executable {
			t.Error("reused approval on a different target")
		}
	}
	o.Columns[1].Scale = 6
	if stale := build(t, objects, approve); stale.Executable || !slices.Contains(stale.Blockers, "unmatched_type_approval") {
		t.Fatal("reused approval on a different structure")
	}
}

func TestOutOfScopeDeclarations(t *testing.T) {
	for _, c := range []catalog.Column{
		{Type: "numeric", Precision: 38, Scale: -1}, {Type: "decimal", Precision: 39, Scale: 3},
		{Type: "date", Scale: 1}, {Type: "datetimeoffset", Scale: 8}, {Type: "money", Precision: 18, Scale: 4},
		{Type: "varbinary", MaxBytes: -1}, {Type: "binary", MaxBytes: 8001}, {Type: "timestamptz"},
	} {
		o := basicTable("invalid")
		c.Name, c.Ordinal = "v", 2
		o.Columns = append(o.Columns, c)
		p := build(t, []catalog.Object{o}, nil)
		if p.Executable || p.Objects[0].Decision != plan.Blocked || p.Objects[0].Mappings[1].Decision != plan.Blocked {
			t.Errorf("unsafe declaration %s", c.Type)
		}
	}
}

func TestLegacyRulesStayBoundToBasicTypes(t *testing.T) {
	c, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	delete(r.Profile.Capabilities, "core_types_v2")
	delete(r.Profile.Environment.Settings, "time_mode")
	delete(r.Profile.Environment.Settings, "ifun_datetime_mode")
	legacy := plan.Plan{Contract: plan.Contract{FormatVersion: 1, Rules: plan.LegacyRules}}
	c.Target.SchemaMappings = nil // v1 predates explicit schema maps.
	o := basicTable("old")
	o.Columns = append(o.Columns, catalog.Column{Ordinal: 2, Name: "title", Type: "nvarchar", MaxBytes: 32})
	seal := func() catalog.Inventory {
		inv, err := catalog.Seal(catalog.Snapshot{Source: catalog.Source{Kind: "sqlserver", ServerFingerprint: "source", Database: "db", ProductVersion: "16", Schemas: c.Source.Schemas}, Objects: []catalog.Object{o}})
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	p, err := legacy.Rebuild(seal(), c, r)
	if err != nil || !p.Executable || p.Rules != plan.LegacyRules || p.FormatVersion != 1 || len(p.Objects[0].Mappings) != 0 {
		t.Fatal("basic v1 no longer usable", err)
	}
	dir := filepath.Join(t.TempDir(), "v1")
	if err := p.Publish(dir); err != nil {
		t.Fatal(err)
	}
	old, err := plan.Read(filepath.Join(dir, "plan.json"), p.PlanHash)
	if err != nil {
		t.Fatal(err)
	}
	o.Columns[1].Type = "bit"
	q, err := old.Rebuild(seal(), c, r)
	if err != nil || q.Executable || q.Objects[0].Decision != plan.Blocked {
		t.Fatal("legacy rules admitted new domain")
	}
}

func TestMeasuredPrecisionAndRowBudget(t *testing.T) {
	o := basicTable("capacity")
	o.Columns = append(o.Columns, catalog.Column{Ordinal: 2, Name: "n", Type: "numeric", Precision: 38, Scale: 4})
	p := build(t, []catalog.Object{o}, func(_ *config.Config, r *profile.Report) {
		c := r.Profile.Capabilities["max_decimal_precision"]
		c.VerifiedCount = 37
		r.Profile.Capabilities["max_decimal_precision"] = c
	})
	if p.Executable || p.Target.DecimalPrecision != 37 || p.Objects[0].Mappings[1].Decision != plan.Blocked || !slices.Contains(p.Objects[0].Reasons, "target_type_range") {
		t.Fatal("target precision was ignored")
	}
	o.Columns[1] = catalog.Column{Ordinal: 2, Name: "wide", Type: "binary", MaxBytes: 8000}
	p = build(t, []catalog.Object{o}, nil)
	if p.Executable || p.Objects[0].Decision != plan.Blocked {
		t.Fatal("overwide fixed slot")
	}
	o.Columns[1].Type = "varbinary"
	p = build(t, []catalog.Object{o}, nil)
	if p.Executable || p.Objects[0].Decision != plan.OverrideRequired || !p.Objects[0].Mappings[1].Narrowing ||
		!slices.Contains(p.Objects[0].Mappings[1].Behavior, "inline_row_budget") {
		t.Fatal("future row width not reported")
	}
}

func TestMandatoryInlineWidthCannotBeApproved(t *testing.T) {
	// With two columns the 7900-byte profile leaves 7826 bytes after
	// the row header, two column headers and the four-byte primary key.
	for _, tc := range []struct {
		name, kind string
		width      int
		decision   plan.Decision
	}{
		{"oversized char", "char", 8000, plan.Blocked},
		{"char without overhead", "char", 7900, plan.Blocked},
		{"binary without overhead", "binary", 7900, plan.Blocked},
		{"one byte over", "binary", 7827, plan.Blocked},
		{"exact binary fit", "binary", 7826, plan.Auto},
		{"exact minimum char fit", "char", 7826, plan.OverrideRequired},
		{"variable may fit", "varbinary", 8000, plan.OverrideRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := basicTable("capacity")
			o.Columns = append(o.Columns, catalog.Column{Ordinal: 2, Name: "wide", Type: tc.kind, MaxBytes: tc.width, Nullable: true})
			p := build(t, []catalog.Object{o}, nil)
			entry := p.Objects[0]
			if entry.Decision != tc.decision || entry.Mappings[1].Decision != tc.decision || p.Executable != (tc.decision == plan.Auto) {
				t.Fatalf("table %s, column %s, executable %t", entry.Decision, entry.Mappings[1].Decision, p.Executable)
			}
			switch tc.decision {
			case plan.Blocked:
				if ddl, err := p.DDL(); err != nil || len(ddl) != 0 || entry.TypeApprovalHash != "" {
					t.Fatal("offered approval or DDL for an impossible row")
				}
			case plan.OverrideRequired:
				q := build(t, []catalog.Object{o}, func(c *config.Config, _ *profile.Report) { c.Policy.TypeApprovals = []string{entry.TypeApprovalHash} })
				if !q.Executable || !q.Objects[0].Mappings[1].Narrowing {
					t.Fatal("lost conditional value preflight")
				}
			}
		})
	}
	// Count nullable slots together and use UTF-16 units for nchar.
	o := basicTable("combined")
	o.Columns = append(o.Columns, catalog.Column{Ordinal: 2, Name: "a", Type: "nchar", MaxBytes: 200, Nullable: true},
		catalog.Column{Ordinal: 3, Name: "b", Type: "binary", MaxBytes: 7723, Nullable: true})
	p := build(t, []catalog.Object{o}, nil)
	if p.Objects[0].Decision != plan.OverrideRequired {
		t.Fatal("minimum of exactly 7900 bytes should fit")
	}
	approval := p.Objects[0].TypeApprovalHash
	o.Columns[2].MaxBytes++
	q := build(t, []catalog.Object{o}, func(c *config.Config, _ *profile.Report) { c.Policy.TypeApprovals = []string{approval} })
	if q.Executable || q.Objects[0].Decision != plan.Blocked || q.Objects[0].TypeApprovalHash != "" {
		t.Fatal("combined fixed slots exceeded the budget")
	}
}

func TestOrderedIntegerKeyRequiresProof(t *testing.T) {
	p := build(t, []catalog.Object{basicTable("events")}, nil)
	o := p.Objects[0]
	if k, ok := o.OrderedIntegerKey(); !ok || k != 0 {
		t.Fatal("lost exact integer key")
	}
	for _, mutate := range []func(*plan.Entry){
		func(o *plan.Entry) { o.PrimaryKey = nil },
		func(o *plan.Entry) { o.PrimaryKey = []string{"i", "other"} },
		func(o *plan.Entry) { o.Direct = &plan.Direct{} },
		func(o *plan.Entry) { o.Spool = true },
		func(o *plan.Entry) { o.Mappings = nil },
		func(o *plan.Entry) { o.Columns[0].Nullable = true },
		func(o *plan.Entry) { o.Columns[0].Type = "varchar" },
		func(o *plan.Entry) { o.Mappings[0].Transform = &plan.Transformation{} },
		func(o *plan.Entry) { o.Mappings[0].Narrowing = true },
		func(o *plan.Entry) { o.Mappings[0].Target = "FLOAT" },
		func(o *plan.Entry) { o.Mappings[0].Canonical.Width = 16 },
	} {
		other := o
		other.Columns = slices.Clone(o.Columns)
		other.Mappings = slices.Clone(o.Mappings)
		mutate(&other)
		if _, ok := other.OrderedIntegerKey(); ok {
			t.Fatal("used an unproved order or key mapping")
		}
	}
	full, err := p.Hash()
	if err != nil {
		t.Fatal(err)
	}
	p.Verification.Level = "sampled"
	if sample, err := p.Hash(); err != nil || sample == full {
		t.Fatal("verification level missing from approval hash")
	}
}
