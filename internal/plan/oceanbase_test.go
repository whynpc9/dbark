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
)

func oceanInputs(t *testing.T, source string, change func(*catalog.Object)) (catalog.Inventory, config.Config, profile.Report) {
	t.Helper()
	r, err := profile.Read("../../evidence/targets/oceanbase_mysql/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	o := basicTable("Orders")
	o.DefinitionDigest = artifact.SHA256([]byte("physical"))
	cfg := config.Config{Source: config.Source{Kind: source, Schemas: []string{"dbo"}}, Target: config.Target{Kind: "oceanbase_mysql", Namespace: "dest", SchemaMappings: []config.SchemaMapping{{Source: "dbo"}}},
		Policy: config.Policy{Consistency: "frozen_writes", ExistingObjects: "fail", NoStableKey: "table_spool"}, Limits: config.Limits{ChunkTargetRows: 2, ChunkMaxBytes: 1 << 20}, Verification: config.Verification{Level: "full"}}
	o.Columns = append(o.Columns, catalog.Column{Ordinal: 2, Name: "n", Type: "decimal", Precision: 38, Scale: 8, MaxBytes: 17})
	if source == "postgresql" {
		o.Columns[1].Type = "numeric"
		for i := range o.Columns {
			o.Columns[i].Postgres = &catalog.PostgresType{Family: "builtin", Modifier: -1}
		}
	}
	if change != nil {
		change(&o)
	}
	snapshot := catalog.Snapshot{Source: catalog.Source{Kind: source, Database: "sales", ServerFingerprint: "server", ProductVersion: "16", Schemas: cfg.Source.Schemas}, Objects: []catalog.Object{o}}
	var inv catalog.Inventory
	if source == "postgresql" {
		col := &o.Columns[1]
		if col.Precision > 0 {
			col.Postgres.Modifier = 4 + (col.Precision << 16) + (col.Scale & 2047)
		}
		inv, err = catalog.SealPostgres(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		inv.FormatVersion = catalog.PostgresStructureVersion
		inv.Objects[0].PrimaryIndex = &structure.Rule{Method: "btree", Kind: structure.Primary, Unique: true, Keys: []structure.Key{{Name: "i"}}}
		inv.InventoryHash, err = inv.Hash()
	} else {
		inv, err = catalog.Seal(snapshot)
	}
	if err != nil {
		t.Fatal(err)
	}
	return inv, cfg, r
}

func TestOceanBaseApprovals(t *testing.T) {
	for _, src := range []string{"sqlserver", "postgresql"} {
		t.Run(src, func(t *testing.T) {
			inv, cfg, r := oceanInputs(t, src, nil)
			p, err := plan.Build(inv, cfg, r)
			if err != nil {
				t.Fatal(err)
			}
			if src == "postgresql" {
				if p.Executable || p.Objects[0].TypeApprovalHash == "" {
					t.Fatal("missing numeric NaN gate", p.Objects[0].Reasons)
				}
				cfg.Policy.TypeApprovals = []string{p.Objects[0].TypeApprovalHash}
				p, err = plan.Build(inv, cfg, r)
			}
			if err != nil || !p.Executable || p.FormatVersion != 14 || p.Rules != src+"_oceanbase_mysql_v1" || p.Tables()[0].PhysicalName() != "orders" {
				t.Fatal("route not executable", err, p.Target.Missing, p.Blockers, p.Objects[0].Reasons)
			}
			ddl, err := p.DDL()
			if err != nil || !strings.Contains(string(ddl), "DECIMAL(38,8)") || !strings.Contains(p.Tables()[0].InsertSQL(), "?,?") {
				t.Fatal("missing exact DDL or binds", err)
			}
			if _, err = p.Embedded(p.PlanHash); err != nil {
				t.Fatal(err)
			}
			for _, mutate := range []func(*plan.Plan){
				func(q *plan.Plan) { q.Rules = plan.PostgresDM8Rules },
				func(q *plan.Plan) { q.FormatVersion = plan.CrossVersion },
				func(q *plan.Plan) { q.Objects[0].Mappings[0].Target = "DOUBLE" },
				func(q *plan.Plan) {
					q.Policy.NoStableKey = "table_generation"
					q.Objects[0].Direct = &plan.Direct{Strategy: "table_generation"}
				},
			} {
				q := p
				q.Objects = slices.Clone(p.Objects)
				q.Objects[0].Mappings = slices.Clone(p.Objects[0].Mappings)
				mutate(&q)
				q.PlanHash, _ = q.Hash()
				if _, err = q.Embedded(q.PlanHash); err == nil {
					t.Fatal("forged approval")
				}
			}
			for _, key := range []string{"strong_read_route", "controller_mutex", "namespace_guard", "physical_identity", "ddl_reconciliation", "transactional_ddl", "oceanbase_mysql_v1", "max_index_bytes", "max_identifier_bytes", "max_decimal_precision", "max_decimal_scale", "warning_rejection"} {
				bad := r
				bad.Profile.Capabilities = maps.Clone(r.Profile.Capabilities)
				delete(bad.Profile.Capabilities, key)
				if p, err := plan.Build(inv, cfg, bad); err != nil || p.Executable || !slices.Contains(p.Target.Missing, key) {
					t.Fatal("missing evidence", key, err, p.Target.Missing)
				}
			}
		})
	}
}

func TestOceanBaseBoundaries(t *testing.T) {
	for _, test := range []struct {
		source string
		p, s   int
		ok     bool
	}{
		{"postgresql", 65, 30, true}, {"postgresql", 66, 30, false}, {"postgresql", 65, 31, false}, {"postgresql", 0, 0, false},
		{"sqlserver", 38, 30, true}, {"sqlserver", 38, 31, false},
	} {
		inv, cfg, r := oceanInputs(t, test.source, func(o *catalog.Object) {
			o.Name = strings.Repeat("名", 24)
			n := &o.Columns[len(o.Columns)-1]
			n.Precision, n.Scale = test.p, test.s
		})
		p, err := plan.Build(inv, cfg, r)
		if err != nil {
			t.Fatal(err)
		}
		o := p.Objects[0]
		if len(o.PhysicalName()) > 64 || !o.Names.Shortened || (o.Decision != plan.Blocked) != test.ok {
			t.Fatal(test, o.Reasons)
		}
	}
}

func TestOceanBaseExecutionLimits(t *testing.T) {
	inv, cfg, r := oceanInputs(t, "sqlserver", nil)
	p, err := plan.Build(inv, cfg, r)
	if err != nil || !p.Executable {
		t.Fatal(err, p.Blockers)
	}
	ddl, err := p.CreateTable(p.Tables()[0])
	if err != nil {
		t.Fatal(err)
	}
	stmt, marker := plan.OceanBaseTableDDL(ddl, "run")
	if len(stmt) <= len(ddl) || !strings.HasSuffix(stmt, " COMMENT = '"+marker+"'") {
		t.Fatal("missing ownership proof")
	}
	for _, n := range []int{len(ddl), len(stmt) - 1, len(stmt)} {
		bounded := r
		bounded.Profile.Capabilities = maps.Clone(r.Profile.Capabilities)
		c := bounded.Profile.Capabilities["max_statement_bytes"]
		c.VerifiedBytes = int64(n)
		bounded.Profile.Capabilities["max_statement_bytes"] = c
		got, err := plan.Build(inv, cfg, bounded)
		if err != nil || got.Executable != (n >= len(stmt)) || !got.Executable && !slices.Contains(got.Objects[0].Reasons, "statement_limit") {
			t.Fatalf("wire statement bound %d, executable=%t err=%v", n, got.Executable, err)
		}
	}
	for key, value := range map[string]string{
		"load_data": "enabled", "external_loader": "enabled", "ob_read_consistency": "WEAK", "tenant_role": "STANDBY", "tenant_type": "SYS",
		"ob_query_timeout_us": "12000000", "ob_trx_timeout_us": "12000000", "ob_trx_lock_timeout_us": "0", "write_strategy": "load_data",
	} {
		bad := r
		bad.Profile.Environment.Settings = maps.Clone(r.Profile.Environment.Settings)
		bad.Profile.Environment.Settings[key] = value
		if plan.OceanBaseVerified(bad) {
			t.Fatal("accepted untested session setting", key)
		}
	}
}

func TestOceanBaseIdentifierConflicts(t *testing.T) {
	for _, name := range []string{"DBK_ledger", "chunk_receipts", "Migration_Jobs", "has.slash", "has`quote", "nonbmp🧪"} {
		inv, cfg, r := oceanInputs(t, "sqlserver", func(o *catalog.Object) { o.Name = name })
		if p, err := plan.Build(inv, cfg, r); err != nil || p.Executable {
			t.Fatal("unsafe name", name, err)
		}
	}
	inv, cfg, r := oceanInputs(t, "sqlserver", func(o *catalog.Object) { o.Columns[1].Name = "Ｉ" })
	p, err := plan.Build(inv, cfg, r)
	if err != nil || p.Executable || !slices.Contains(p.Objects[0].Reasons, "column_name_collision") {
		t.Fatal("normalized column conflict not detected", err, p.Objects[0].Reasons)
	}
}
