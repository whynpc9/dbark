//go:build kingbasees

package main_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

func kbSQL(t *testing.T, d testkit.SQLTarget, q string) string {
	t.Helper()
	return d.Admin(t, "\\connect dbark_probe\n"+q)
}

func (m *migration) kbStatus(t *testing.T) load.Status {
	t.Helper()
	out := m.cli(t, 0, "status", "--run-dir", "run")
	var s load.Status
	if json.Unmarshal([]byte(out), &s) != nil || s.RunID == "" {
		t.Fatal("status")
	}
	return s
}

func (m *migration) kbReady(t *testing.T) {
	t.Helper()
	r := m.verify(t, 0)
	if r.Status != "READY_FOR_CUTOVER" || r.Coverage.Matched != 2 || !r.Coverage.ExactTargetScope || r.Constraints != "validated" {
		t.Fatal("incomplete verification")
	}
	if s := m.kbStatus(t); !s.ReadyForCutover || s.Target.CompletedChunks != 4 || s.Target.LoadedRows != 5 || len(s.Differences) > 0 {
		t.Fatal("ledger mismatch", s)
	}
}

func TestPostgresKingbaseMigration(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and licensed KingbaseES")
	}
	db := pgSource25(t)
	d := testkit.StartSQLTarget(t, "kingbasees")
	bin := testkit.BuildTagged(t, "dbark", "kingbasees")
	t.Run("offline", func(t *testing.T) {
		m := kbIsolated(t, db, d, bin, "dbark_offline_25")
		var h capture.Header
		if json.Unmarshal([]byte(m.cli(t, 0, m.exportArgs("offline")...)), &h) != nil || h.PlanHash != m.plan.PlanHash || len(h.CaptureHash) != 64 {
			t.Fatal("package header")
		}
		m.env[0] = "SRC8="
		if err := os.Remove(m.file("freeze.json")); err != nil {
			t.Fatal(err)
		}
		m.cli(t, 0, "apply", "--package", "offline", "--expected-plan-hash", h.PlanHash, "--expected-capture-hash", h.CaptureHash, "--run-dir", "run", "--yes")
		m.cli(t, 0, "verify", "--package", "offline", "--run-dir", "run", "--level", "full")
		if s := m.kbStatus(t); !s.ReadyForCutover || s.Target.LoadedRows != 5 {
			t.Fatal("offline load incomplete")
		}
	})
	m := pgMigration(t, db, bin, "dbark_probe", d.URL(), d.CAFile)
	m.pgApprove(t)
	m.capture(t, "capture.json", 0)
	writeFile(t, m.file("migration.yaml"), []byte(strings.Replace(m.yaml, "workers: 1", "workers: 3", 1)))
	m.cli(t, 0, m.applyArgs("run")...)
	m.cli(t, 3, m.applyArgs("second")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.kbReady(t)
	// Independent ksql assertions use native literals and no dbark decoder.
	if got := kbSQL(t, d, `SELECT count(*),count(label),count(*) FILTER(WHERE label=''),
 count(*) FILTER(WHERE id=-9223372036854775808 AND qty=-2147483648 AND rank25=-32768 AND active AND amount=-123456789012345678901234567890.12345678 AND label='中文🧪é  '),
 count(*) FILTER(WHERE id=9223372036854775807 AND qty=2147483647 AND rank25=32767 AND NOT active AND amount=999999999999999999999999999999.99999999),
 count(*) FILTER(WHERE id=0 AND label IS NULL AND active IS NULL AND amount IS NULL)
 FROM dbark_probe."sale""25";
 SELECT count(*) FROM dbark_probe.empty25;`); got != "5|4|1|1|1|1\n0" {
		t.Fatal("independent native result mismatch", got)
	}
	kbSQL(t, d, `UPDATE dbark_probe."sale""25" SET label=NULL WHERE id=-1;`)
	if r := m.verify(t, 6); r.Status != "BLOCKED" {
		t.Fatal("empty and NULL compared equal")
	}
	kbSQL(t, d, `UPDATE dbark_probe."sale""25" SET label='' WHERE id=-1;`)
	m.kbReady(t)
	kbSQL(t, d, `ALTER ROLE dbark_probe SET ora_input_emptystr_isnull=on;`)
	m.cli(t, 3, "status", "--run-dir", "run")
	kbSQL(t, d, `ALTER ROLE dbark_probe RESET ora_input_emptystr_isnull;
 DROP TABLE dbark_probe.empty25;
 CREATE TABLE dbark_probe.empty25 (id smallint PRIMARY KEY);
 ALTER TABLE dbark_probe.empty25 OWNER TO dbark_probe;`)
	m.cli(t, 7, "status", "--run-dir", "run")
	m.cli(t, 7, "verify", "--run-dir", "run")
}
