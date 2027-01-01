//go:build kingbasees

package main_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func TestPostgresKingbaseStructures(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and licensed KingbaseES")
	}
	db := pgStructureSource(t)
	d := testkit.StartSQLTarget(t, "kingbasees")
	bin := testkit.BuildTagged(t, "dbark", "kingbasees")
	t.Run("reconcile", func(t *testing.T) {
		const ns = "dbark_recovery_27"
		m := kbFresh(t, db, d, bin, ns)
		m.pgApproveActions(t, 2, "accept_nulls", "validate")
		m.pgFreezeSequences(t)
		m.capture(t, "capture.json", 0)
		fault := testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults")
		out := fault.RunIn(t, m.dir, append(m.env, "DBARK_TEST_POINT=after_setval"), m.applyArgs("run")...)
		m.safe(t, out.Stdout+out.Stderr)
		if out.Code != 99 || !strings.Contains(out.Stderr, "DBARK_PAUSED after_setval") {
			t.Fatal("missing interruption", out)
		}
		if got := kbSQL(t, d, "SELECT last_value,is_called FROM dbark_recovery_27.shared27;"); got != "902|f" {
			t.Fatal("expected persisted setval", got)
		}
		if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
			t.Fatal(err)
		}
		m.cli(t, 0, "resume", "--run-dir", "run")
		m.pgVerifyStructures(t)
		if got := kbSQL(t, d, "SELECT last_value,is_called FROM dbark_recovery_27.shared27;"); got != "902|f" {
			t.Fatal("recover changed allocation", got)
		}
		// KES skips internal FK triggers on DISABLE TRIGGER ALL. Replace
		// the actual constraint with an identical declaration and a new OID.
		for _, o := range m.plan.Objects {
			if o.Name == "link27" {
				name := o.PhysicalName()
				kbSQL(t, d, "ALTER TABLE dbark_recovery_27.child27 DROP CONSTRAINT "+name+"; ALTER TABLE dbark_recovery_27.child27 ADD CONSTRAINT "+name+" FOREIGN KEY(parent_id) REFERENCES dbark_recovery_27.parent27(id) ON DELETE CASCADE;")
			}
		}
		m.cli(t, 7, "status", "--run-dir", "run")
	})
	t.Run("offline_override", func(t *testing.T) { pgKingbaseOverride(t, d, bin) })
	m := pgMigration(t, db, bin, "dbark_probe", d.URL(), d.CAFile)
	m.pgApproveActions(t, 2, "accept_nulls", "validate")
	m.pgFreezeSequences(t)
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	r := m.pgVerifyStructures(t)
	if !r.ReadyForCutover || r.Constraints != "validated" || r.Sequences != "validated" || len(r.Generators) != 2 ||
		r.Views.Compiled != "passed" || r.Views.ResultValidated != "passed" || len(r.StructureChanges) != 2 || !m.kbStatus(t).ReadyForCutover {
		t.Fatalf("incomplete verification %s %s %v %v %v", r.Constraints, r.Sequences, r.Generators, r.Views, r.StructureChanges)
	}
	if got := kbSQL(t, d, `SELECT * FROM dbark_probe.v27 ORDER BY id;
 SELECT last_value,is_called FROM dbark_probe.shared27;
 SELECT last_value,is_called FROM dbark_probe.fresh27;
 SELECT count(*) FROM pg_constraint WHERE connamespace='dbark_probe'::regnamespace AND NOT convalidated;`); got != "5|9|101\n8|9|900\n902|f\n123|f\n0" {
		t.Fatal("native golden values", got)
	}
	// Only the disposable application fixture allocates numbers after cutover.
	if got := kbSQL(t, d, `INSERT INTO dbark_probe.parent27(extra,alt) VALUES(NULL,NULL) RETURNING id,qty,total;
 INSERT INTO dbark_probe.child27(parent_id) VALUES(902) RETURNING id;
 DELETE FROM dbark_probe.parent27 WHERE id=902;
 SELECT count(*) FROM dbark_probe.child27 WHERE parent_id=902;`); got != "902|7|9\n905\n0" {
		t.Fatal("future defaults or cascade", got)
	}
	m.cli(t, 7, "status", "--run-dir", "run")
	m.cli(t, 7, "verify", "--level", "full", "--run-dir", "run")
}

func pgKingbaseOverride(t *testing.T, d testkit.SQLTarget, bin testkit.Binary) {
	db := pgSource25(t)
	db.SQL(t, `CREATE TABLE src.goods27(id serial PRIMARY KEY, qty int);
 CREATE TABLE src.empty_serial27(id smallserial PRIMARY KEY);
 SELECT setval('src.empty_serial27_id_seq',400,true);
 CREATE SEQUENCE src."re'start27" AS bigint START 100;
 SELECT setval('src."re''start27"',23,false);
 INSERT INTO src.goods27(qty) VALUES(4),(NULL),(4);
 CREATE VIEW src.review27 AS WITH items AS (SELECT qty FROM src.goods27) SELECT qty FROM items;
 GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;
 GRANT SELECT ON ALL SEQUENCES IN SCHEMA src TO reader25;`)
	m := kbFresh(t, db, d, bin, "dbark_offline_27")
	m.pgInspectAll(t)
	draft := m.pgPlan(t, "review", 3)
	var a config.ViewApproval
	for _, o := range draft.Objects {
		if o.Kind != "view" {
			continue
		}
		v := o.Conversion
		if v.Failure == nil || v.Failure.Construct != "WITH" || len(v.Dependencies) != 1 {
			t.Fatalf("missing CTE decision %+v", v)
		}
		a = config.ViewApproval{ID: o.StableID, SourceDigest: o.DefinitionDigest, Grammar: v.Grammar, Target: o.TargetName, Columns: v.Columns, Dependencies: v.Dependencies,
			Ref: "DBA-27", Reason: "inline a nonrecursive CTE", TestRecord: "TEST-27"}
	}
	doc, err := json.Marshal(struct {
		config.ViewApproval
		SQL string `json:"sql"`
	}{a, `SELECT "qty" FROM "dbark_offline_27"."goods27"`})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, m.file("review.json"), doc)
	m.yaml += "policy: {view_overrides: [{file: review.json, sha256: " + artifact.SHA256(doc) + "}]}\n"
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.plan = m.pgPlan(t, "approved", 0)
	m.pgFreezeSequences(t)
	var h capture.Header
	if json.Unmarshal([]byte(m.cli(t, 0, m.exportArgs("bundle")...)), &h) != nil || h.PlanHash != m.plan.PlanHash || len(h.CaptureHash) != 64 {
		t.Fatal("invalid package")
	}
	m.env[0] = "SRC8="
	if err := os.Remove(m.file("freeze.json")); err != nil {
		t.Fatal(err)
	}
	args := []string{"apply", "--package", "bundle", "--expected-plan-hash", h.PlanHash, "--expected-capture-hash", h.CaptureHash, "--run-dir", "run", "--yes"}
	writeFile(t, m.file("review.json"), append(doc, ' '))
	m.cli(t, 2, args...)
	writeFile(t, m.file("review.json"), doc)
	m.cli(t, 0, args...)
	m.cli(t, 0, "verify", "--package", "bundle", "--run-dir", "run", "--level", "full")
	var r verify.Report
	if artifact.Decode([]byte(readFile(t, m.file("run/verify.json"))), &r) != nil || !r.ReadyForCutover || len(r.Views.Objects) != 1 ||
		r.Views.Objects[0].OverrideSHA256 != artifact.SHA256(doc) || r.Views.ResultValidated != "passed" || r.SourceProof != "sealed_independent_scan" {
		t.Fatal("missing offline proof", r.Views)
	}
	if got := kbSQL(t, d, `SELECT count(*),count(qty),sum(qty) FROM dbark_offline_27.review27;
 SELECT pg_get_serial_sequence('dbark_offline_27.goods27','id');
 SELECT last_value,is_called FROM dbark_offline_27.empty_serial27_id_seq;
 SELECT last_value,is_called FROM dbark_offline_27."re'start27";`); got != "3|2|8\ndbark_offline_27.goods27_id_seq\n401|f\n23|f" {
		t.Fatal("missing view or ownership", got)
	}
	kbSQL(t, d, `CREATE OR REPLACE VIEW dbark_offline_27.review27 AS SELECT qty FROM dbark_offline_27.goods27 WHERE false;`)
	m.cli(t, 7, "status", "--run-dir", "run")
}

func (m *migration) pgVerifyStructures(t *testing.T) verify.Report {
	t.Helper()
	m.cli(t, 0, "verify", "--level", "full", "--run-dir", "run")
	var report verify.Report
	if artifact.Decode([]byte(readFile(t, m.file("run/verify.json"))), &report) != nil || !report.ReadyForCutover || report.PlanHash != m.plan.PlanHash || report.CaptureHash != m.hash {
		t.Fatal("inconsistent full verification")
	}
	// A composite primary key uses the durable encrypted table spool.
	files, err := os.ReadDir(m.file("scratch"))
	if err != nil || len(files) != 1 || !files[0].IsDir() {
		t.Fatal("spool missing or scratch retained", err)
	}
	return report
}
