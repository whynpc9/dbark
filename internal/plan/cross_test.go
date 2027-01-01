package plan_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/value"
)

func TestCrossRouteApprovals(t *testing.T) {
	_, cfg, kb := basicPostgres(t, nil)
	cfg.Source = config.Source{Kind: "sqlserver", Schemas: []string{"dbo"}}
	cfg.Target.SchemaMappings[0].Source = "dbo"
	cfg.Policy.NoStableKey = "table_spool"
	table := basicTable("bills")
	table.DefinitionDigest = artifact.SHA256([]byte("bills"))
	table.Columns = append(table.Columns, catalog.Column{Ordinal: 2, Name: "amount", Type: "decimal", Precision: 38, Scale: 8, MaxBytes: 17})
	sql, err := catalog.Seal(catalog.Snapshot{Source: catalog.Source{Kind: "sqlserver", Database: "orders", ServerFingerprint: "instance", ProductVersion: "16", Schemas: cfg.Source.Schemas}, Objects: []catalog.Object{table}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Build(sql, cfg, kb)
	if err != nil || !p.Executable || p.CanonicalVersion() != value.Version || p.FormatVersion != 13 || p.Target.Kind != "kingbasees" || p.Rules != "sqlserver_kingbasees_v1" {
		t.Fatal("missing independent SQL Server contract", err, p.Blockers, p.Target.Missing)
	}
	if !strings.Contains(p.Tables()[0].InsertSQL(), "$2::numeric(38,8)") || !slices.Contains(p.Target.Required, "kingbase_structure_v3") {
		t.Fatal("missing typed binding or proof")
	}
	if _, err := p.Embedded(p.PlanHash); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*plan.Plan){
		func(p *plan.Plan) { p.Target.Kind = "dm8" },
		func(p *plan.Plan) { p.Verification.Level = "sampled" },
		func(p *plan.Plan) { p.Policy.TypeApprovals = []string{strings.Repeat("d", 64)} },
		func(p *plan.Plan) { p.Source.Kind = "postgresql" },
		func(p *plan.Plan) { p.Rules = plan.KingbaseStructureRules },
		func(p *plan.Plan) { p.FormatVersion = plan.ViewVersion },
		func(p *plan.Plan) { p.Objects[0].Mappings[1].Target = "REAL" },
	} {
		bad := p
		bad.Objects = slices.Clone(p.Objects)
		bad.Objects[0].Mappings = slices.Clone(p.Objects[0].Mappings)
		edit(&bad)
		bad.PlanHash, _ = bad.Hash()
		if _, err := bad.Embedded(bad.PlanHash); err == nil {
			t.Fatal("accepted altered route or mapping")
		}
	}
	crossPrecision(t, sql, cfg, kb)
	delete(kb.Evidence.Observations, "kingbase_structure_v3")
	if draft, err := plan.Build(sql, cfg, kb); err != nil || draft.Executable || !slices.Contains(draft.Target.Missing, "kingbase_structure_v3") {
		t.Fatal("unverified target accepted", err)
	}
	dm, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	if draft, err := plan.Build(sql, cfg, dm); err == nil && draft.Executable {
		t.Fatal("borrowed another target profile")
	}
	if !plan.Supports("postgresql", "dm8") || !plan.Supports("sqlserver", "kingbasees") || plan.Supports("dm8", "kingbasees") {
		t.Fatal("route registry")
	}
}

func crossPrecision(t *testing.T, inv catalog.Inventory, cfg config.Config, target profile.Report) {
	t.Helper()
	target.Profile.Capabilities = maps.Clone(target.Profile.Capabilities)
	cap := target.Profile.Capabilities["max_decimal_precision"]
	cap.VerifiedCount = 37
	target.Profile.Capabilities["max_decimal_precision"] = cap
	if draft, err := plan.Build(inv, cfg, target); err != nil || draft.Executable {
		t.Fatal("accepted inadequate decimal precision", err)
	}
}

func TestCrossPostgresDM8Contract(t *testing.T) {
	inv, cfg, _ := typedPostgres(t, nil)
	dm, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Target.Kind = "dm8"
	cfg.Target.Namespace = "DBARK_PROBE"
	if _, err := plan.Build(inv, cfg, dm); err == nil {
		t.Fatal("accepted a typed inventory without PostgreSQL structure evidence")
	}
	inv.FormatVersion = catalog.PostgresStructureVersion
	inv.Objects[0].PrimaryIndex = &structure.Rule{Method: "btree", Kind: structure.Primary, Unique: true, Keys: []structure.Key{{Name: inv.Objects[0].PrimaryKey[0]}}}
	inv.InventoryHash, err = inv.Hash()
	if err != nil {
		t.Fatal(err)
	}
	draft, err := plan.Build(inv, cfg, dm)
	if err != nil {
		t.Fatal(err)
	}
	if draft.Executable || draft.Objects[0].Decision != plan.OverrideRequired || draft.Objects[0].TypeApprovalHash == "" {
		t.Fatalf("missing NaN approval %v %+v", err, draft.Objects[0].Reasons)
	}
	cfg.Policy.TypeApprovals = []string{draft.Objects[0].TypeApprovalHash}
	p, err := plan.Build(inv, cfg, dm)
	if err != nil || !p.Executable || p.FormatVersion != 13 || p.Rules != "postgresql_dm8_v1" || p.CanonicalVersion() != value.PostgresVersion {
		t.Fatal("missing PostgreSQL to DM8 contract", err, p.Blockers, p.Target.Missing)
	}
	if _, err := p.Embedded(p.PlanHash); err != nil {
		t.Fatal(err)
	}
	crossPrecision(t, inv, cfg, dm)
	for name, edit := range map[string]func(*plan.Plan){
		"approval": func(p *plan.Plan) { p.Policy.TypeApprovals = nil },
		"extra": func(p *plan.Plan) {
			p.Policy.TypeApprovals = append(slices.Clone(p.Policy.TypeApprovals), strings.Repeat("f", 64))
		},
		"sampled":     func(p *plan.Plan) { p.Verification.Level = "sampled" },
		"evidence":    func(p *plan.Plan) { p.Policy.Consistency = "immutable_source" },
		"codec":       func(p *plan.Plan) { p.Objects[0].Mappings[0].Encoding = value.Version },
		"declaration": func(p *plan.Plan) { p.Objects[0].Mappings[3].Target = "FLOAT" },
		"target":      func(p *plan.Plan) { p.Target.Kind = "kingbasees" },
		"route":       func(p *plan.Plan) { p.Rules = plan.Rules },
	} {
		bad := p
		bad.Objects = slices.Clone(p.Objects)
		bad.Objects[0].Mappings = slices.Clone(p.Objects[0].Mappings)
		edit(&bad)
		bad.PlanHash, _ = bad.Hash()
		if _, err := bad.Embedded(bad.PlanHash); err == nil {
			t.Error("accepted rehashed plan", name)
		}
	}
}
