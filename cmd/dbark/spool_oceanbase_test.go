//go:build oceanbase

package main_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

func (s oceanSuite) heap(t *testing.T, offline bool) testkit.Database {
	t.Helper()
	db := s.sourceDB(t)
	table, typ, prefix, grant := "src.heap28", "varchar(40)", "", "; GRANT SELECT ON src.heap28 TO reader25;"
	if s.source == "sqlserver" {
		table, typ, prefix, grant = "dbo.heap28", "nvarchar(40)", "USE dbark8\n", ";"
	}
	if !offline {
		if s.source == "sqlserver" {
			prefix += "DROP TABLE dbo.sale30,dbo.empty30;\n"
		} else {
			prefix += "DROP TABLE src.sale30,src.empty30;\n"
		}
	}
	rows := "(4,'NEVER_LOG'),(4,'NEVER_LOG'),(NULL,NULL),(NULL,NULL),(8,'')"
	if offline {
		rows += ",(8,'')"
	}
	db.SQL(t, prefix+"CREATE TABLE "+table+"(n int,memo "+typ+"); INSERT INTO "+table+" VALUES "+rows+grant)
	return db
}

func (s oceanSuite) offline(t *testing.T) {
	f, m := s.approved(t, s.heap(t, true))
	drop := "DROP SCHEMA src CASCADE;"
	if s.source == "sqlserver" {
		drop = "DROP DATABASE dbark8"
	}
	m.packageProof(t, drop, func(t *testing.T) {
		if s.sql(t, f, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE()") != "0" {
			t.Fatal("package failure modified the target")
		}
	})
	m.scanPilot(t)
}

func (s oceanSuite) spool(t *testing.T) {
	db := s.heap(t, false)
	for _, id := range []string{"R-T15", "R-T16", "R-T17"} {
		t.Run(id, func(t *testing.T) {
			f, m := s.approved(t, db)
			if tables := m.plan.Tables(); len(tables) != 1 || !tables[0].Spool || tables[0].Direct != nil {
				t.Fatal("not a sealed spool")
			}
			chunks := m.captureSpool(t, s.fault, id == "R-T15")
			proxy := s.proxy(t)
			c := interruptedChunk{migration: m}
			state := func() string {
				return s.sql(t, f, `SELECT CONCAT_WS('|',(SELECT COUNT(*) FROM heap28),
                    (SELECT COUNT(*) FROM chunk_receipts WHERE completed=1),(SELECT COUNT(*) FROM table_receipts),job_state) FROM migration_jobs`)
			}
			var before load.Run
			switch id {
			case "R-T15":
				c.chunk = chunks[1].ID
				c.visible = func(t *testing.T, committed bool) {
					if committed || state() != "2|1|0|LOADING" {
						t.Fatal("uncommitted block visible")
					}
				}
				before = c.disrupt(t, s.fault, "before_commit", "delay", proxy)
				s.waitRelease(t, f)
				// Both named locks are free, but the old transaction
				// still owns a writer slot until the proxy releases COMMIT.
				if out := m.cli(t, 5, "resume", "--run-dir", "run", "--plan", "approved/plan.json"); !strings.Contains(out, "RECOVERY_REQUIRED") || state() != "2|1|0|LOADING" {
					t.Fatal("admitted a controller while old writer still live")
				}
				if err := proxy.Release(); err != nil {
					t.Fatal(err)
				}
				until := time.Now().Add(10 * time.Second)
				for !proxy.Dropped() || state() != "4|2|0|LOADING" {
					if time.Now().After(until) {
						t.Fatal("missing original COMMIT")
					}
					time.Sleep(50 * time.Millisecond)
				}
				s.sql(t, f, "UPDATE chunk_receipts SET generation_no=2")
				m.cli(t, 7, "resume", "--run-dir", "run", "--plan", "approved/plan.json")
				if state() != "4|2|0|LOADING" {
					t.Fatal("foreign generation used")
				}
				s.sql(t, f, "UPDATE chunk_receipts SET generation_no=1")
			case "R-T16", "R-T17":
				point := "ob_before_table_receipt"
				if id == "R-T17" {
					point = "ob_before_table_commit"
				}
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				p := c.pauseChunk(t, ctx, s.fault, point, proxy)
				before = p.before
				if state() != "5|3|0|LOADING" {
					t.Fatal("premature publication")
				}
				if id == "R-T16" {
					if err := p.cmd.Process.Kill(); err != nil {
						t.Fatal(err)
					}
					if err := p.cmd.Wait(); err == nil || p.cmd.ProcessState.Exited() || state() != "5|3|0|LOADING" {
						t.Fatal("kill before table receipt failed")
					}
				} else {
					if err := proxy.Arm(); err != nil {
						t.Fatal(err)
					}
					p.proceed(t, m, 5)
					if !proxy.Dropped() || state() != "5|3|1|LOADING" {
						t.Fatal("missing durable receipt after COMMIT response loss")
					}
				}
			}
			s.waitRelease(t, f)
			m.planForResume(t)
			c.resume(t, nil, false)
			after, err := load.Read(m.file("run"))
			if err != nil || after.Identity != before.Identity || !slices.Equal(after.Tables, before.Tables) || len(after.UnknownChunks) > 0 || state() != "5|3|1|DATA_LOADED" {
				t.Fatal("replayed or replaced heap", err)
			}
			m.cli(t, 0, "verify", "--level", "full", "--run-dir", "run")
			if !m.liveStatus(t).ReadyForCutover || s.sql(t, f, `SELECT COUNT(*),SUM(n=4 AND memo='NEVER_LOG'),SUM(n IS NULL AND memo IS NULL) FROM heap28`) != "5\t2\t2" {
				t.Fatal("lost duplicate rows")
			}
			if id == "R-T17" {
				t.Run("multiplicity", func(t *testing.T) {
					for _, sql := range []string{"INSERT INTO heap28 VALUES(4,'NEVER_LOG')", "DELETE FROM heap28 WHERE n=4 LIMIT 2", "INSERT INTO heap28 VALUES(NULL,NULL)"} {
						s.sql(t, f, sql)
						m.cli(t, 6, "verify", "--run-dir", "run")
					}
					s.sql(t, f, "DELETE FROM heap28 WHERE n IS NULL LIMIT 1;INSERT INTO heap28 VALUES(4,'NEVER_LOG')")
					m.cli(t, 0, "verify", "--run-dir", "run")
				})
			}
			m.scanPilot(t)
		})
	}
}
