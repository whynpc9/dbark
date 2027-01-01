//go:build oceanbase

package main_test

import (
	"fmt"
	"testing"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/verify"
)

func (s oceanSuite) pilot(t *testing.T) {
	db := crossSource(t, s.source, s.source+"-oceanbase_mysql")
	want := "1"
	if s.source == "postgresql" {
		db.SQL(t, `CREATE ROLE reader25 LOGIN PASSWORD '`+db.Password+`';
GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO reader25;
GRANT USAGE ON SCHEMA src TO reader25;
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;`)
		want = "t"
	}
	f := s.fixture(t, db)
	native := func(t *testing.T, route string) {
		if db.SQL(t, readFile(t, pilotDir+route+"-source.sql")) != want {
			t.Fatal("native source golden check")
		}
		if s.sql(t, f, readFile(t, pilotDir+route+"-target.sql")) != "1" {
			t.Fatal("OceanBase native golden check")
		}
	}
	handoff := func(t *testing.T, m *migration, r verify.Report) string {
		b, err := load.ReadBinding(m.file("run"))
		if err != nil || b.IdentityHash != r.IdentityHash || b.RunID != r.RunID || b.PlanHash != r.PlanHash || b.CaptureHash != r.CaptureHash {
			t.Fatal("handoff binding")
		}
		if s.sql(t, f, fmt.Sprintf(`UPDATE migration_jobs SET job_state='WRITES_OPEN'
          WHERE job_state='READY_FOR_CUTOVER' AND run_id='%s' AND identity_hash='%s' AND catalog_hash='%s';
          SELECT ROW_COUNT()`, b.RunID, b.IdentityHash, b.ControlHash)) != "1" {
			t.Fatal("handoff did not affect one job")
		}
		state := m.status(t)
		if state.Status != "WRITES_OPEN" || state.RunID != r.RunID {
			t.Fatal("handoff not observed")
		}
		// A second NULL exercises the explicitly approved uniqueness policy.
		s.sql(t, f, "INSERT INTO account29 VALUES(9,NULL)")
		for i := 704; i <= 705; i++ {
			if i == 705 {
				m.cli(t, 7, "resume", "--run-dir", "run")
				m.cli(t, 7, "verify", "--run-dir", "run")
				m.cli(t, 3, "cleanup", "--run-dir", "run")
			}
			if s.sql(t, f, fmt.Sprintf("INSERT INTO bill29(id,acct,price) VALUES(%d,9,33);SELECT extended FROM bill29 WHERE id=%d", i, i)) != "33" {
				t.Fatal("application default or stored calculation")
			}
		}
		if s.sql(t, f, "SELECT (SELECT COUNT(*) FROM bill29),job_state FROM migration_jobs") != "5\tWRITES_OPEN" {
			t.Fatal("old run modified application writes")
		}
		return state.Status
	}
	f.pilot(t, []config.StructureApproval{{Action: "accept_nulls"}, {Action: "validate"}}, native, handoff)
}
