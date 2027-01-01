//go:build dm8

package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestCleanupSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-cleanup")
	}
	db := testkit.StartDM8(t)
	dsn, ca := db.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	fault := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA heaps
GO
CREATE TABLE heaps.items22 (id int PRIMARY KEY, n int)
INSERT heaps.items22 VALUES(1,11),(2,22)
CREATE TABLE heaps.events22 (n int)
INSERT heaps.events22 VALUES(1),(1),(2),(3)`)
	m.planDirect(t, false)
	m.stopDDL(t, fault, "after_direct_batch", m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 7, "cleanup", "--run-dir", "run")
	m.stopDDL(t, fault, "after_direct_batch", "resume", "--run-dir", "run")
	m.cli(t, 0, "resume", "--run-dir", "run")
	b, err := load.ReadBinding(m.file("run"))
	if err != nil || len(b.Retired) != 2 {
		t.Fatal("missing retired generation", err)
	}
	stage := func(g load.Generation) string {
		hash, _ := artifact.Hash([]string{"stage", b.RunID, g.TableID, fmt.Sprint(g.Number)})
		return "DBK_G_" + strings.ToUpper(hash[:32])
	}
	g := b.Retired[0]
	name := stage(g)
	old := `DBARK_PROBE."` + name + `"`
	check := func(rows int) {
		t.Helper()
		condition := `(SELECT COUNT(*) FROM DBARK_PROBE."events22")=4 AND (SELECT COUNT(*) FROM DBARK_PROBE."items22")=2`
		for _, retired := range b.Retired {
			condition += fmt.Sprintf(` AND (SELECT COUNT(*) FROM DBARK_PROBE."%s")=%d
 AND (SELECT SUM(ROW_QTY) FROM DBARK_PROBE.CHUNK_RECEIPTS WHERE PHYSICAL_ID=%d)=2`, stage(retired), rows, retired.PhysicalID)
		}
		db.AssertSQL(t, condition)
	}
	check(2)
	// The target ledger must authorize the exact retired physical copy.
	m.cli(t, 3, "cleanup", "--run-dir", "run")
	db.Admin(t, "GRANT SELECT ON SYS.DBA_DEPENDENCIES TO DBARK_PROBE;")
	preview := func(args ...string) string {
		t.Helper()
		var result struct {
			Dry     bool               `json:"dry_run"`
			Hash    string             `json:"cleanup_hash"`
			Actions []load.RetiredData `json:"generations"`
		}
		out := m.cli(t, 0, append([]string{"cleanup", "--run-dir", "run"}, args...)...)
		if json.Unmarshal([]byte(out), &result) != nil || !result.Dry || len(result.Hash) != 64 || len(result.Actions) != len(b.Retired) {
			t.Fatal("incorrect cleanup preview", out)
		}
		for i, a := range result.Actions {
			if a.Generation != b.Retired[i] || a.Rows != 2 {
				t.Fatal("incorrect retired copy", out)
			}
		}
		return result.Hash
	}
	first := preview()
	if preview("--dry-run") != first {
		t.Fatal("unstable dry-run")
	}
	clean := func(code int, approved string, args ...string) {
		t.Helper()
		m.cli(t, code, append([]string{"cleanup", "--run-dir", "run", "--yes", "--expected-cleanup-hash", approved}, args...)...)
	}
	check(2)
	clean(7, "wrong")
	m.cli(t, 2, "cleanup", "--run-dir", "run", "--yes")
	m.cli(t, 2, "cleanup", "--run-dir", "run", "--dry-run=false")
	paused := *m
	paused.bin = fault
	args := []string{"cleanup", "--run-dir", "run", "--yes", "--expected-cleanup-hash", first}
	paused.failAtCheckpoint(t, "before_cleanup_locks", 7, func() {
		db.Admin(t, "CREATE VIEW SYSDBA.USES_RETIRED AS SELECT * FROM "+old+";")
	}, args...)
	db.Admin(t, "DROP VIEW SYSDBA.USES_RETIRED;")
	db.Admin(t, "CREATE SYNONYM SYSDBA.ALIAS_RETIRED FOR "+old+";")
	m.cli(t, 7, "cleanup", "--run-dir", "run")
	db.Admin(t, "DROP SYNONYM SYSDBA.ALIAS_RETIRED;")
	db.Admin(t, `GRANT UPDATE ("n") ON DBARK_PROBE."items22" TO PUBLIC;`)
	clean(7, first)
	m.cli(t, 7, "resume", "--run-dir", "run")
	m.cli(t, 7, "verify", "--run-dir", "run")
	db.Admin(t, `REVOKE UPDATE ON DBARK_PROBE."items22" FROM PUBLIC;`)
	db.Admin(t, "CREATE VIEW DBARK_PROBE.IN_USE AS SELECT * FROM "+old+";")
	clean(7, first)
	db.Admin(t, "DROP VIEW DBARK_PROBE.IN_USE;")
	db.Admin(t, fmt.Sprintf("UPDATE DBARK_PROBE.TABLE_GENERATIONS SET LOAD_STATE='RETIRING' WHERE PHYSICAL_ID=%d; COMMIT;", g.PhysicalID))
	clean(7, first)
	db.Admin(t, fmt.Sprintf("UPDATE DBARK_PROBE.TABLE_GENERATIONS SET LOAD_STATE='RETIRED' WHERE PHYSICAL_ID=%d; COMMIT;", g.PhysicalID))
	db.Admin(t, "ALTER TABLE "+old+" RENAME TO FOREIGN22;\nCREATE TABLE "+old+` ("n" INT);
INSERT INTO `+old+` VALUES (1);
COMMIT;`)
	clean(7, first)
	db.AssertSQL(t, "(SELECT COUNT(*) FROM "+old+")=1")
	db.Admin(t, "DROP TABLE "+old+";\nALTER TABLE DBARK_PROBE.FOREIGN22 RENAME TO "+name+";")
	check(2)
	m.stopDDL(t, fault, "after_cleanup_delete", args...)
	// Session disappearance alone does not prove the writer barrier has
	// drained. Prove exclusive ownership independently with the native
	// client, which releases the lock on exit. Never retry the DELETE.
	db.WaitSQL(t, `NOT EXISTS (SELECT 1 FROM V$SESSIONS WHERE USER_NAME='DBARK_PROBE')`, 10*time.Second)
	db.WaitSQL(t, `DBMS_LOCK.REQUEST(2 * (SELECT ID FROM SYS.SYSOBJECTS WHERE NAME='DBARK_PROBE' AND TYPE$='SCH') + 1,6,0,FALSE)=0`, 10*time.Second)
	check(2)
	if preview() != first {
		t.Fatal("interrupted cleanup changed the ledger")
	}
	m.verify(t, 0)
	clean(7, first)
	approved := preview("--include-verify-details")
	details := m.file("run/verify-details.enc")
	if err := os.Rename(details, details+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(details+".saved", details); err != nil {
		t.Fatal(err)
	}
	clean(7, approved, "--include-verify-details")
	if err := os.Remove(details); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(details+".saved", details); err != nil {
		t.Fatal(err)
	}
	paused.failAtCheckpoint(t, "after_cleanup_delete", 7, func() {
		if err := os.Rename(details, details+".saved"); err != nil {
			t.Fatal(err)
		}
		writeFile(t, details, []byte("unrelated"))
	}, "cleanup", "--run-dir", "run", "--yes", "--expected-cleanup-hash", approved, "--include-verify-details")
	if readFile(t, details) != "unrelated" {
		t.Fatal("cleanup removed a replacement file")
	}
	if err := os.Rename(details+".saved", details); err != nil {
		t.Fatal(err)
	}
	check(2)
	writeFile(t, m.file("run/untouched"), []byte("keep"))
	clean(0, approved, "--include-verify-details")
	check(0)
	if _, err := os.Lstat(details); !os.IsNotExist(err) || readFile(t, m.file("run/untouched")) != "keep" {
		t.Fatal("incorrect file cleanup")
	}
	m.cli(t, 0, "status", "--run-dir", "run")
	m.verify(t, 0)
	if out := m.cli(t, 0, "cleanup", "--run-dir", "run"); !strings.Contains(out, `"generations":[]`) {
		t.Fatal("already cleaned generation listed", out)
	}
	// V15. A session without any dbark claim updates a value without
	// changing either the row count or the high water mark.
	db.Admin(t, `UPDATE DBARK_PROBE."items22" SET "n"=333 WHERE "id"=1;
COMMIT;`)
	m.cli(t, 7, "cleanup", "--run-dir", "run")
	db.Admin(t, `UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='DATA_LOADED';
COMMIT;`)
	m.cli(t, 7, "resume", "--run-dir", "run")
	db.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."items22" WHERE "n"=333)`)
}
