package plan_test

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

func basicPostgres(t *testing.T, change func(*catalog.Object)) (catalog.Inventory, config.Config, profile.Report) {
	t.Helper()
	o := catalog.Object{Schema: "src", Kind: "table", Name: `订单"25`, DefinitionDigest: artifact.SHA256([]byte("oid:file")),
		Structure: catalog.Structure{PrimaryKey: []string{`i"d`}, Columns: []catalog.Column{
			{Ordinal: 1, Name: "a", Type: "character varying", MaxBytes: 400, Nullable: true},
			{Ordinal: 2, Name: `i"d`, Type: "int", MaxBytes: 4},
			{Ordinal: 3, Name: "f", Type: "boolean", MaxBytes: 1, Nullable: true},
			{Ordinal: 4, Name: "n", Type: "numeric", Precision: 38, Scale: 8, Nullable: true},
		}}}
	if change != nil {
		change(&o)
	}
	inv, err := catalog.Seal(catalog.Snapshot{Source: catalog.Source{Kind: "postgresql", Database: "sales", ProductVersion: "17.6", ServerFingerprint: "cluster", Schemas: []string{"src"}}, Objects: []catalog.Object{o}})
	if err != nil {
		t.Fatal(err)
	}
	c := config.Config{Source: config.Source{Kind: "postgresql", Schemas: []string{"src"}}, Target: config.Target{Kind: "kingbasees", Namespace: "dest", SchemaMappings: []config.SchemaMapping{{Source: "src"}}},
		Policy: config.Policy{Consistency: "frozen_writes", ExistingObjects: "fail"}, Limits: config.Limits{ChunkTargetRows: 2, ChunkMaxBytes: 1 << 20}, Verification: config.Verification{Level: "full"}}
	r, err := profile.Read("../../evidence/targets/kingbasees/profile.json")
	if err != nil || !plan.KingbaseVerified(r) {
		t.Fatal("missing live KingbaseES evidence", err)
	}
	return inv, c, r
}

func TestKingbasePlanAndTypedDDL(t *testing.T) {
	inv, c, r := basicPostgres(t, nil)
	p, err := plan.Build(inv, c, r)
	if err != nil || !p.Executable || p.Rules != plan.KingbaseRules || !p.MatchesConfig(c) || len(p.Tables()) != 1 {
		t.Fatal(err, p.Blockers, p.Target.Missing)
	}
	o := p.Objects[0]
	sql, err := p.CreateTable(o)
	if err != nil || !strings.Contains(sql, `CREATE TABLE "dest"."订单""25"`) || !strings.Contains(sql, `"n" NUMERIC(38,8)`) ||
		!strings.Contains(sql, `PRIMARY KEY ("i""d")`) || o.InsertSQL() != `INSERT INTO "dest"."订单""25" ("a","i""d","f","n") VALUES ($1,$2,$3,$4::numeric(38,8))` {
		t.Fatal("unexpected DDL or binds", err, sql, o.InsertSQL())
	}
	if i, ok := o.OrderedIntegerKey(); !ok || i != 1 {
		t.Fatal("PK ordinal")
	}
	dir := filepath.Join(t.TempDir(), "plan")
	if err := p.Publish(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Read(filepath.Join(dir, "plan.json"), p.PlanHash); err != nil {
		t.Fatal(err)
	}
	p.Objects[0].Mappings[0].Target = "TEXT"
	p.PlanHash, _ = p.Hash()
	if _, err := p.Embedded(p.PlanHash); err == nil {
		t.Fatal("rewritten mapping accepted")
	}
	if _, err := plan.Build(inv, config.Config{Source: c.Source, Target: config.Target{Kind: "dm8"}}, r); err == nil {
		t.Fatal("unapproved cross route")
	}
}

func TestKingbaseRequiresIndependentEvidence(t *testing.T) {
	inv, c, r := basicPostgres(t, nil)
	p, err := plan.Build(inv, c, r)
	if err != nil || !p.Executable {
		t.Fatal(err)
	}
	for _, required := range []string{"kingbase_basic_v1", "empty_string", "null", "transactional_ddl", "max_identifier_bytes", "warning_rejection", "claim_wait_commit", "session_identity", "commit_reconciliation", "reliable_chunk_recovery"} {
		if !slices.Contains(p.Target.Required, required) {
			t.Fatal("missing gate", required)
		}
	}
	for _, k := range p.Target.Required {
		missing := r
		missing.Evidence.Observations = maps.Clone(r.Evidence.Observations)
		delete(missing.Evidence.Observations, k)
		draft, err := plan.Build(inv, c, missing)
		if err != nil || draft.Executable || plan.KingbaseVerified(missing) || !slices.Contains(draft.Target.Missing, k) || draft.Objects[0].Decision != plan.Unverified {
			t.Fatal("accepted without evidence for", k, err)
		}
	}
	for _, setting := range []string{"ora_input_emptystr_isnull", "tls", "encoding", "isolation", "session_timezone", "write_strategy"} {
		wrong := r
		wrong.Profile.Environment.Settings = maps.Clone(r.Profile.Environment.Settings)
		wrong.Profile.Environment.Settings[setting] = "other"
		draft, err := plan.Build(inv, c, wrong)
		if err != nil || draft.Executable || plan.KingbaseVerified(wrong) {
			t.Fatal("unexpected environment", setting)
		}
	}
	for _, missing := range []string{"profile_id", "environment_fingerprint"} {
		wrong := r
		if missing == "profile_id" {
			wrong.Profile.ID = ""
		} else {
			wrong.Profile.EnvironmentFingerprint = ""
		}
		draft, err := plan.Build(inv, c, wrong)
		if err != nil || draft.Executable || plan.KingbaseVerified(wrong) {
			t.Fatal("missing target binding", missing)
		}
	}
	other, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, report := range []profile.Report{other, {}, {Profile: r.Profile}} {
		draft, err := plan.Build(inv, c, report)
		if err != nil || draft.Executable || draft.Publish(filepath.Join(t.TempDir(), "blocked")) != nil {
			t.Fatal("missing or foreign profile did not produce a reviewable blocked plan", err)
		}
	}
}

func TestKingbaseRejectsOutOfScopeDeclarations(t *testing.T) {
	for name, edit := range map[string]func(*catalog.Object){
		"unkeyed":          func(o *catalog.Object) { o.PrimaryKey = nil },
		"composite":        func(o *catalog.Object) { o.PrimaryKey = append(o.PrimaryKey, "a") },
		"noninteger":       func(o *catalog.Object) { o.Columns[1].Type = "boolean" },
		"system_name":      func(o *catalog.Object) { o.Columns[0].Name = "ctid" },
		"control_name":     func(o *catalog.Object) { o.Name = "MIGRATION_JOBS" },
		"index_name":       func(o *catalog.Object) { o.Name = "DBK_PK_test" },
		"identifier_bytes": func(o *catalog.Object) { o.Name = strings.Repeat("表", 22) },
		"text":             func(o *catalog.Object) { o.Columns[0].Type = "text" },
		"unbounded":        func(o *catalog.Object) { o.Columns[0].MaxBytes = -1 },
		"domain":           func(o *catalog.Object) { o.Columns[0].Type = "src.int" },
		"negative_scale":   func(o *catalog.Object) { o.Columns[3].Scale = -1 },
		"generated":        func(o *catalog.Object) { o.Columns[3].Features = []string{"generated"} },
		"inherits":         func(o *catalog.Object) { o.Features = []string{"inheritance"} },
		"view":             func(o *catalog.Object) { o.Kind = "view" },
	} {
		t.Run(name, func(t *testing.T) {
			inv, c, r := basicPostgres(t, edit)
			p, err := plan.Build(inv, c, r)
			if err != nil || p.Executable || p.Status != "blocked" || p.Objects[0].Decision != plan.Blocked {
				t.Fatal("not blocked", err)
			}
			if ddl, err := p.DDL(); err != nil || len(ddl) != 0 {
				t.Fatal("partial DDL")
			}
			if err := p.Publish(filepath.Join(t.TempDir(), "blocked")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
