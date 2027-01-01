//go:build oceanbase

package main_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/target/obdriver"
	"github.com/whynpc9/dbark/internal/testkit"
)

func (s oceanSuite) approved(t *testing.T, db testkit.Database) (crossFixture, *migration) {
	t.Helper()
	f := s.fixture(t, db)
	m := f.migration(t)
	m.crossApprove(t, m.crossInspect(t))
	return f, m
}

func (s oceanSuite) interrupted(t *testing.T, db testkit.Database) (crossFixture, interruptedChunk) {
	t.Helper()
	f, m := s.approved(t, db)
	sealed := m.capture(t, "capture.json", 0)
	var id string
	for _, tbl := range sealed.Tables {
		if len(tbl.Chunks) == 3 && tbl.Chunks[1].Rows == 2 {
			id = tbl.Chunks[1].ID
		}
	}
	if id == "" {
		t.Fatal("missing two-row middle chunk")
	}
	visible := func(t *testing.T, committed bool) {
		t.Helper()
		want := "2\t0\t0"
		if committed {
			want = "4\t1\t0"
		}
		got := s.sql(t, f, fmt.Sprintf(`SELECT (SELECT COUNT(*) FROM sale30),SUM(chunk_id='%s'),
          SUM(completed<>1 OR claim_pid<>final_pid OR claim_xid<>final_xid) FROM chunk_receipts`, id))
		if got != want {
			t.Fatalf("visible rows, receipts or transaction identity %q, want %q", got, want)
		}
	}
	wait := func(t *testing.T) {
		t.Helper()
		// ID2 links the blocking transaction to the still-live old session.
		until := time.Now().Add(6 * time.Second)
		for {
			n := s.sql(t, f, `SELECT COUNT(*) FROM oceanbase.GV$OB_LOCKS l
              JOIN information_schema.processlist w ON l.session_id=w.id
              JOIN information_schema.processlist h ON l.id2=h.id
              WHERE w.db=DATABASE() AND h.db=DATABASE() AND w.id<>h.id
              AND l.type='TR' AND l.lmode='NONE' AND l.request='X' AND l.block=1
              AND LOWER(w.info) LIKE 'insert into %chunk_receipts%'`)
			if n == "1" {
				visible(t, false)
				return
			}
			if time.Now().After(until) {
				t.Fatal("missing concurrent claim waiting for old COMMIT")
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
	return f, interruptedChunk{m, id, func(t *testing.T, committed bool) {
		visible(t, committed)
		s.waitRelease(t, f)
	}, wait}
}

func (s oceanSuite) recovery(t *testing.T) {
	db := s.sourceDB(t)
	s.guardCases(t, db)
	exerciseChunkRecovery(t, s.target.Address, s.fault, func(t *testing.T, _ int) interruptedChunk {
		_, c := s.interrupted(t, db)
		return c
	}, func(t *testing.T, m *migration) {
		f := crossFixture{namespace: m.plan.Target.Namespace}
		if got := s.sql(t, f, `SELECT COUNT(*),COUNT(DISTINCT chunk_id),SUM(row_qty),
          SUM(completed<>1 OR claim_pid<>final_pid OR claim_xid<>final_xid),
          (SELECT COUNT(*) FROM table_receipts),(SELECT COUNT(*) FROM sale30) FROM chunk_receipts`); got != "4\t4\t5\t0\t2\t5" {
			t.Fatal("ledger or native data mismatch", got)
		}
		m.verify(t, 0)
	})
	t.Run("R-T13", func(t *testing.T) { s.ddlRecovery(t, db) })
}

func (s oceanSuite) guardKeys(t *testing.T, f crossFixture) (string, string) {
	t.Helper()
	id, err := strconv.ParseInt(s.sql(t, f, "SELECT tenant_id FROM oceanbase.DBA_OB_TENANTS"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return obdriver.Guard(id, f.namespace, 1), obdriver.Guard(id, f.namespace, 2)
}

// A dead process may remain SESSION_KILLED on the server for a few
// seconds. Start the next controller only after both locks are released.
// The independent old worker transaction may still be live (R-T07).
func (s oceanSuite) waitRelease(t *testing.T, f crossFixture) {
	t.Helper()
	a, b := s.guardKeys(t, f)
	until := time.Now().Add(15 * time.Second)
	for {
		if s.sql(t, f, fmt.Sprintf("SELECT IS_USED_LOCK('%s') IS NULL AND IS_USED_LOCK('%s') IS NULL", a, b)) == "1" {
			return
		}
		if time.Now().After(until) {
			t.Fatal("controller locks not released by the server")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (s oceanSuite) proxy(t *testing.T) *faultproxy.Proxy {
	t.Helper()
	proxy, err := faultproxy.Start(t.Context(), s.target.Address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proxy.Close)
	return proxy
}

func (s oceanSuite) guardCases(t *testing.T, db testkit.Database) {
	t.Helper()
	for _, scenario := range []string{"R-T08", "R-T09", "R-T10", "R-T11", "R-T18", "R-T19", "receipt_drift", "truncated_table"} {
		t.Run(scenario, func(t *testing.T) {
			f, c := s.interrupted(t, db)
			m := c.migration
			proxy := s.proxy(t)
			switch scenario {
			case "R-T09":
				c.disrupt(t, s.fault, "after_claim", "compete", proxy)
			case "R-T11":
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				p := c.pauseChunk(t, ctx, s.fault, "after_claim", proxy)
				a, b := s.guardKeys(t, f)
				pid, err := strconv.ParseInt(s.sql(t, f, fmt.Sprintf(`SELECT id FROM information_schema.processlist
                    WHERE db=DATABASE() AND id=IS_USED_LOCK('%s') AND id=IS_USED_LOCK('%s')
                    AND EXISTS (SELECT 1 FROM oceanbase.GV$OB_TRANSACTION_SCHEDULERS x
                      JOIN information_schema.processlist w ON w.id=x.session_id
                      WHERE w.db=DATABASE() AND w.id<>IS_USED_LOCK('%s') AND x.state='EXPLICIT_ACTIVE')`, a, b, a)), 10, 64)
				if err != nil || pid <= 0 {
					t.Fatal("missing independent controller and active writer")
				}
				s.sql(t, f, fmt.Sprintf("KILL CONNECTION %d", pid))
				p.proceed(t, m, 5)
				if st := m.status(t); st.Cache == nil || st.Cache.Status != "RECOVERY_REQUIRED" {
					t.Fatal("control loss was not reported")
				}
				c.visible(t, false)
			default:
				c.disrupt(t, s.fault, "after_claim", "kill", proxy)
			}
			if scenario == "R-T10" {
				m.cli(t, 3, m.applyArgs("other")...)
				if _, err := os.Stat(m.file("other/run.json")); !os.IsNotExist(err) {
					t.Fatal("second job took ownership")
				}
			}
			m.planForResume(t)
			switch scenario {
			case "R-T08":
				out := s.fault.RunIn(t, m.dir, append(m.env, "DBARK_TEST_POINT=ob_weak_read", "DBARK_TEST_CHUNK="+c.chunk), "resume", "--run-dir", "run")
				m.safe(t, out.Stdout+out.Stderr)
				if out.Code != 5 || !strings.Contains(out.Stderr, "DBARK_WEAK") {
					t.Fatal("weak routing was not detected during reconciliation", out.Code, out.Stderr)
				}
				c.visible(t, false)
			case "receipt_drift", "truncated_table":
				if scenario == "receipt_drift" {
					s.sql(t, f, "UPDATE chunk_receipts SET descriptor=REPEAT('0',64) WHERE row_qty>0")
				} else {
					s.sql(t, f, "TRUNCATE TABLE empty30")
				}
				m.cli(t, 7, "resume", "--run-dir", "run")
				m.cli(t, 7, "status", "--run-dir", "run")
				c.visible(t, false)
				return
			case "R-T18", "R-T19":
				if scenario == "R-T18" {
					writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, `"writes_stopped":true`, `"writes_stopped":false`, 1)))
					m.cli(t, 3, "resume", "--run-dir", "run")
					writeFile(t, m.file("freeze.json"), []byte(m.proof))
				} else {
					table := "src.sale30"
					if s.source == "sqlserver" {
						table = "dbark8.dbo.sale30"
					}
					stats := "SELECT COUNT(*),MAX(id) FROM " + table + ";"
					before := db.SQL(t, stats)
					db.SQL(t, "UPDATE "+table+" SET qty=42 WHERE id=0;")
					defer db.SQL(t, "UPDATE "+table+" SET qty=1 WHERE id=0 AND qty=42;")
					if db.SQL(t, stats) != before {
						t.Fatal("changed count or max")
					}
					m.cli(t, 7, "resume", "--run-dir", "run")
					db.SQL(t, "UPDATE "+table+" SET qty=1 WHERE id=0;")
				}
				if _, err := os.Stat(m.file("run/source-interrupted")); err != nil {
					t.Fatal("missing continuity marker", err)
				}
				m.cli(t, 3, "resume", "--run-dir", "run")
				c.visible(t, false)
				return
			}
			c.resume(t, nil, false)
			m.verify(t, 0)
		})
	}
}

func (s oceanSuite) ddlRecovery(t *testing.T, db testkit.Database) {
	for _, test := range []struct{ name, point string }{
		{"bootstrap", "after_control_ddl"}, {"intent", "after_ddl"}, {"unowned", "after_ddl"},
		{"altered", "after_ddl"}, {"populated", "after_ddl"}, {"view", "after_view_ddl"}, {"foreign", "after_foreign_ddl"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.name == "view" {
				if s.source == "sqlserver" {
					db.SQL(t, "USE dbark8\nSET ANSI_NULLS ON\nSET QUOTED_IDENTIFIER ON\nGO\nCREATE VIEW dbo.v30 AS SELECT id,qty FROM dbo.sale30 WHERE qty>0")
					defer db.SQL(t, "USE dbark8\nGO\nDROP VIEW dbo.v30")
				} else {
					db.SQL(t, "CREATE VIEW src.v30 AS SELECT id,qty FROM src.sale30 WHERE qty>0;GRANT SELECT ON src.v30 TO reader25;")
					defer db.SQL(t, "DROP VIEW src.v30;")
				}
			}
			if test.name == "foreign" {
				if s.source == "sqlserver" {
					db.SQL(t, `USE dbark8
ALTER TABLE dbo.empty30 ADD parent BIGINT
GO
ALTER TABLE dbo.empty30 ADD CONSTRAINT owner30 FOREIGN KEY(parent) REFERENCES dbo.sale30(id)`)
				} else {
					db.SQL(t, `ALTER TABLE src.empty30 ADD COLUMN parent bigint;
ALTER TABLE src.empty30 ADD CONSTRAINT owner30 FOREIGN KEY(parent) REFERENCES src.sale30(id);`)
				}
			}
			f, m := s.approved(t, db)
			m.capture(t, "capture.json", 0)
			out := s.fault.RunIn(t, m.dir, append(m.env, "DBARK_TEST_POINT="+test.point), m.applyArgs("run")...)
			m.safe(t, out.Stdout+out.Stderr)
			if out.Code != 99 || !strings.Contains(out.Stderr, "DBARK_PAUSED "+test.point) {
				t.Fatal("missing implicit DDL commit", out.Code, out.Stderr)
			}
			s.waitRelease(t, f)
			m.planForResume(t)
			name := m.plan.Tables()[0].PhysicalName()
			switch test.name {
			case "view":
				name = "v30"
			case "bootstrap":
				name = "migration_jobs"
			case "foreign":
				name = "empty30"
				if s.sql(t, f, `SELECT (SELECT COUNT(*) FROM ddl_steps WHERE step_state='INTENT'),
                   (SELECT COUNT(*) FROM information_schema.referential_constraints WHERE constraint_schema=DATABASE())`) != "1\t1" {
					t.Fatal("unconfirmed foreign key missing")
				}
			default:
				if got := m.status(t); got.Status != "PREPARING" || got.Target.LoadedRows != 0 {
					t.Fatal("premature loading")
				}
			}
			object := func() string {
				return s.sql(t, f, "SELECT object_id,data_object_id FROM oceanbase.DBA_OBJECTS WHERE owner=DATABASE() AND object_name='"+name+"' AND object_type IN ('TABLE','VIEW')")
			}
			before := object()
			if before == "" {
				t.Fatal("missing committed object")
			}
			switch test.name {
			case "unowned", "altered", "populated":
				switch test.name {
				case "populated":
					if name == "sale30" {
						s.sql(t, f, "INSERT INTO sale30(id,qty) VALUES(123,1)")
					} else {
						s.sql(t, f, "INSERT INTO empty30(id) VALUES(123)")
					}
				case "unowned":
					s.sql(t, f, "DROP TABLE "+name+";CREATE TABLE "+name+"(id int primary key)")
				case "altered":
					s.sql(t, f, "ALTER TABLE "+name+" ALTER COLUMN id SET DEFAULT 3")
				}
				now := object()
				m.cli(t, 3, "resume", "--run-dir", "run")
				if object() != now || s.sql(t, f, "SELECT COUNT(*) FROM chunk_receipts") != "0" {
					t.Fatal("adopted conflicting DDL")
				}
				return
			}
			m.cli(t, 0, "resume", "--run-dir", "run")
			if object() != before || s.sql(t, f, "SELECT COUNT(*) FROM ddl_steps WHERE step_state<>'EXPECTED'") != "0" {
				t.Fatal("repeated or skipped committed DDL")
			}
			m.verify(t, 0)
			if test.name == "intent" {
				s.sql(t, f, "DELETE FROM table_receipts WHERE row_qty=0")
				m.cli(t, 7, "status", "--run-dir", "run")
				m.cli(t, 7, "verify", "--run-dir", "run")
			}
		})
	}
}
