//go:build kingbasees

package main_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

// PG has no direct keyless transfer. Incomplete exports must restart the
// heap; only authenticated immutable blocks can resume on the same OID.
func TestKingbaseSpool(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and KingbaseES")
	}
	db := pgSource25(t)
	db.SQL(t, `DROP TABLE src.empty25,src."sale""25";
 CREATE TABLE src.heap28 (n integer, memo text);
 INSERT INTO src.heap28 VALUES (4,'NEVER_LOG'),(4,'NEVER_LOG'),(NULL,NULL),(NULL,NULL),(8,'');
 GRANT SELECT ON src.heap28 TO reader25;`)
	d := testkit.StartSQLTarget(t, "kingbasees")
	bin := testkit.BuildTagged(t, "dbark", "kingbasees")
	fault := testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults")
	for i, caseID := range []string{"R-T15", "R-T16", "R-T17"} {
		t.Run(caseID, func(t *testing.T) {
			ns := fmt.Sprintf("dbark_heap28_%d", i)
			m := kbFresh(t, db, d, bin, ns)
			m.pgInspectAll(t)
			m.plan = m.pgPlan(t, "approved", 0)
			if tables := m.plan.Tables(); len(tables) != 1 || !tables[0].Spool || tables[0].Direct != nil {
				t.Fatal("missing immutable block strategy")
			}
			var first, path string
			if caseID == "R-T15" {
				stop := *m
				stop.bin = fault
				stop.env = append(slices.Clone(m.env), "DBARK_TEST_POINT=after_heap_block")
				stop.capture(t, "capture.json", 99)
				dir := m.file("scratch/tables-" + artifact.SHA256([]byte(m.file("capture.json"))))
				for _, p := range []string{m.file("capture.json"), filepath.Join(dir, "manifest.dbk")} {
					if _, err := os.Stat(p); !os.IsNotExist(err) {
						t.Fatal("early approval")
					}
				}
				path = filepath.Join(dir, m.plan.Tables()[0].StableID+"-00000000.data")
				first = readFile(t, path)
			}
			sealed := m.capture(t, "capture.json", 0)
			if sealed.Archive == nil || sealed.Archive.Mode != "table_spool" || len(sealed.Tables) != 1 || len(sealed.Tables[0].Chunks) != 3 || sealed.Tables[0].Rows != 5 {
				t.Fatal("missing spooled rows")
			}
			chunks := sealed.Tables[0].Chunks
			for _, chunk := range chunks {
				if chunk.After != nil || chunk.Through != nil {
					t.Fatal("invented heap cursor")
				}
			}
			proxy := kbRelay(t, d)
			c := interruptedChunk{migration: m, visible: func(t *testing.T, committed bool) {
				if committed || kbSQL(t, d, "SELECT count(*) FROM "+ns+".heap28;") != "2" {
					t.Fatal("unresolved block became visible")
				}
			}}
			state := func() string {
				return kbSQL(t, d, fmt.Sprintf(`SELECT
 (SELECT count(*) FROM %[1]s.heap28),
 (SELECT count(*) FROM %[1]s."CHUNK_RECEIPTS"),
 (SELECT count(*) FROM %[1]s."TABLE_RECEIPTS"),job_state FROM %[1]s."MIGRATION_JOBS";`, ns))
			}
			var run load.Run
			switch caseID {
			case "R-T15":
				if len(first) == 0 || readFile(t, path) == first {
					t.Fatal("reused partial unkeyed export")
				}
				c.chunk = chunks[1].ID
				run = c.disrupt(t, fault, "before_commit", "delay", proxy)
				// The old controller is gone. Its worker still has an
				// uncommitted write and holds the transaction barrier.
				if state() != "2|1|0|LOADING" || kbSQL(t, d, "SELECT count(*) FROM pg_locks WHERE classid='"+ns+"'::regnamespace::oid AND locktype='advisory' AND objid=3 AND granted;") != "1" {
					t.Fatal("missing orphan transaction")
				}
				if out := m.cli(t, 5, "resume", "--run-dir", "run", "--plan", "approved/plan.json"); !strings.Contains(out, "RECOVERY_REQUIRED") || state() != "2|1|0|LOADING" {
					t.Fatal("took over while commit pending")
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
				// No receipt can stand in for a different generation.
				kbSQL(t, d, `UPDATE `+ns+`."CHUNK_RECEIPTS" SET generation_no=generation_no+1;`)
				m.cli(t, 7, "resume", "--run-dir", "run", "--plan", "approved/plan.json")
				if state() != "4|2|0|LOADING" {
					t.Fatal("foreign generation used")
				}
				kbSQL(t, d, `UPDATE `+ns+`."CHUNK_RECEIPTS" SET generation_no=generation_no-1;`)
			case "R-T16", "R-T17":
				point := "kb_before_table_receipt"
				if caseID == "R-T17" {
					point = "kb_before_table_commit"
				}
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				p := c.pauseChunk(t, ctx, fault, point, proxy)
				run = p.before
				if state() != "5|3|0|LOADING" {
					t.Fatal("premature publication")
				}
				if caseID == "R-T16" {
					if err := p.cmd.Process.Kill(); err != nil {
						t.Fatal(err)
					}
					if err := p.cmd.Wait(); err == nil || p.cmd.ProcessState.Exited() {
						t.Fatal("expected process kill")
					}
					if state() != "5|3|0|LOADING" {
						t.Fatal("invented table receipt")
					}
				} else {
					if err := proxy.Arm(); err != nil {
						t.Fatal(err)
					}
					p.proceed(t, m, 5)
					if !proxy.Dropped() || state() != "5|3|1|LOADING" {
						t.Fatal("COMMIT response was not lost after durable table receipt")
					}
				}
			}
			m.planForResume(t)
			c.resume(t, nil, false)
			after, err := load.Read(m.file("run"))
			if err != nil || after.Identity != run.Identity || !slices.Equal(after.Tables, run.Tables) || len(after.UnknownChunks) > 0 || state() != "5|3|1|DATA_LOADED" {
				t.Fatal("replayed or replaced the published heap", err)
			}
			m.cli(t, 0, "verify", "--level", "full", "--run-dir", "run")
			if !m.kbStatus(t).ReadyForCutover || kbSQL(t, d, `SELECT count(*),count(*) FILTER(WHERE n=4 AND memo='NEVER_LOG'),count(*) FILTER(WHERE n IS NULL AND memo IS NULL) FROM `+ns+`.heap28;`) != "5|2|2" {
				t.Fatal("lost duplicate rows")
			}
			if caseID == "R-T17" {
				t.Run("multiplicity", func(t *testing.T) {
					kbSQL(t, d, "INSERT INTO "+ns+".heap28 VALUES(4,'NEVER_LOG');")
					m.cli(t, 6, "verify", "--run-dir", "run")
					kbSQL(t, d, "DELETE FROM "+ns+".heap28 WHERE n=4; INSERT INTO "+ns+".heap28 VALUES(4,'NEVER_LOG');")
					m.cli(t, 6, "verify", "--run-dir", "run")
					// Restore the row count with a different multiplicity.
					kbSQL(t, d, "INSERT INTO "+ns+".heap28 VALUES(NULL,NULL);")
					m.cli(t, 6, "verify", "--run-dir", "run")
					kbSQL(t, d, "DELETE FROM "+ns+".heap28 WHERE n IS NULL; INSERT INTO "+ns+".heap28 VALUES(NULL,NULL),(NULL,NULL),(4,'NEVER_LOG');")
					m.cli(t, 0, "verify", "--run-dir", "run")
				})
			}
			m.scanPilot(t)
		})
	}
}
