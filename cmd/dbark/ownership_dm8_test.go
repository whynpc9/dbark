//go:build dm8

package main_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

// The fault binary exits at the boundary of a real driver call. A silent
// pass or a different failure cannot stand in for the intended interruption.
func (m migration) stopDDL(t *testing.T, bin testkit.Binary, point string, args ...string) {
	t.Helper()
	got := bin.RunIn(t, m.dir, append(m.env, "DBARK_TEST_POINT="+point), args...)
	m.safe(t, got.Stdout+got.Stderr)
	if got.Code != 99 || !strings.Contains(got.Stderr, "DBARK_PAUSED "+point) {
		t.Fatalf("did not reach %s, got %+v", point, got)
	}
}

func (c recoveryCase) approveResume(t *testing.T) {
	t.Helper()
	if err := os.Rename(c.file("approved"), c.file("plan")); err != nil {
		t.Fatal(err)
	}
}

func TestOwnershipSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-ownership")
	}
	db := testkit.StartDM8(t)
	dsn, ca := db.Gateway(t)
	source := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	dmOwnership(t, db, source, testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults"))
}

func dmOwnership(t *testing.T, db testkit.DM8, source *migration, fault testkit.Binary) {
	t.Helper()
	for i, test := range []struct{ name, point, action string }{
		{"R-T09_concurrent_controllers", "after_claim", "compete"},
		{"R-T11_cancel_active_writer", "control_loss", "control_loss"},
		{"R-T11_unclaimed_transaction", "orphan_writer", "delay"},
		{"R-T14_recreated_table", "after_claim", "kill"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := isolated(t, db, source, fmt.Sprintf("DBARK_OWNER%d", i))
			proxy, err := faultproxy.Start(t.Context(), c.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			before := c.disrupt(t, fault, test.point, test.action, proxy)
			c.approveResume(t)
			switch test.point {
			case "orphan_writer":
				db.AssertSQL(t, c.sql(`EXISTS(SELECT 1 FROM V$SESSIONS WHERE USER_NAME='SCHEMA10' AND TRX_ID<>0)`))
				out := c.cli(t, 5, "resume", "--run-dir", "run")
				if !strings.Contains(out, "RECOVERY_REQUIRED") {
					t.Fatal("writer not accounted for", out)
				}
				c.visible(t, false)
				proxy.Close()
				db.WaitSQL(t, c.sql(`NOT EXISTS(SELECT 1 FROM V$SESSIONS WHERE USER_NAME='SCHEMA10' AND TRX_ID<>0)`), 5*time.Second)
			case "control_loss":
				if s := c.status(t); s.Cache == nil || s.Cache.Status != "RECOVERY_REQUIRED" {
					t.Fatal("guard loss was not reported", s)
				}
			}
			if strings.HasPrefix(test.name, "R-T14") {
				for _, o := range c.plan.Tables() {
					if o.Name != `order"line]s` {
						continue
					}
					ddl, err := c.sealed.CreateTable(c.plan, o)
					if err != nil {
						t.Fatal(err)
					}
					db.Admin(t, "DROP TABLE "+o.TargetName+";\n"+ddl)
					c.cli(t, 7, "resume", "--run-dir", "run")
					c.cli(t, 7, "status", "--run-dir", "run")
					db.AssertSQL(t, c.sql(`(SELECT COUNT(*) FROM SCHEMA10."order""line]s")=0
						AND EXISTS(SELECT 1 FROM SCHEMA10.CHUNK_RECEIPTS WHERE ROW_QTY=2)`))
					return
				}
				t.Fatal("fixture table missing")
			}
			c.resume(t, nil, false)
			c.check(t, before)
		})
	}

	t.Run("R-T13_initial_DDL", func(t *testing.T) {
		c := isolated(t, db, source, "DBARK_INITIAL")
		c.stopDDL(t, fault, "after_create_CONTROL", c.applyArgs("run")...)
		c.cli(t, 3, c.applyArgs("other")...)
		c.approveResume(t)
		for _, point := range []string{"after_rename_CONTROL", "before_create_TABLE", "after_create_TABLE", "before_rename_TABLE", "after_rename_TABLE", "before_activation"} {
			c.stopDDL(t, fault, point, "resume", "--run-dir", "run")
			if point != "after_rename_CONTROL" {
				if s := c.status(t); s.Status != "PREPARING" || s.Target.CompletedChunks != 0 {
					t.Fatal("reported progress before activation", s)
				}
			}
			if point == "after_rename_TABLE" {
				db.AssertSQL(t, c.sql(`EXISTS(SELECT 1 FROM SCHEMA10.DDL_STEPS D JOIN DBA_OBJECTS O
					ON D.PHYSICAL_ID=O.OBJECT_ID WHERE O.OWNER='SCHEMA10' AND D.STEP_STATE='INTENT')
					AND NOT EXISTS(SELECT 1 FROM SCHEMA10.TABLE_GENERATIONS)`))
			}
		}
		b, err := load.ReadBinding(c.file("run"))
		if err != nil || b.Preparing || len(b.Tables) != 2 {
			t.Fatal("no durable binding before activation", err)
		}
		db.AssertSQL(t, c.sql(`EXISTS(SELECT 1 FROM SCHEMA10.MIGRATION_JOBS WHERE JOB_STATE='PREPARING')
			AND NOT EXISTS(SELECT 1 FROM SCHEMA10.CHUNK_RECEIPTS)`))
		c.resume(t, nil, false)
		c.check(t, load.Run{Identity: b.Identity, Tables: b.Tables})
	})

	for i, conflict := range []string{"unowned", "replaced", "altered", "intent"} {
		t.Run("R-T13_"+conflict, func(t *testing.T) {
			c := isolated(t, db, source, fmt.Sprintf("DBARK_CONFLICT%d", i))
			point := "after_rename_TABLE"
			if conflict == "unowned" {
				point = "before_create_TABLE"
			}
			c.stopDDL(t, fault, point, c.applyArgs("run")...)
			c.approveResume(t)
			o := c.plan.Tables()[0]
			ddl, err := c.sealed.CreateTable(c.plan, o)
			if err != nil {
				t.Fatal(err)
			}
			switch conflict {
			case "unowned":
				db.Admin(t, ddl)
			case "replaced":
				db.Admin(t, "DROP TABLE "+o.TargetName+";\n"+ddl)
			case "altered":
				db.Admin(t, "ALTER TABLE "+o.TargetName+" ADD EXTRA INT;")
			case "intent":
				db.Admin(t, c.sql("UPDATE SCHEMA10.DDL_STEPS SET EXPECTED_HASH='edited'; COMMIT;"))
			}
			c.cli(t, 7, "resume", "--run-dir", "run")
			db.AssertSQL(t, c.sql(`EXISTS(SELECT 1 FROM SCHEMA10.MIGRATION_JOBS WHERE JOB_STATE='PREPARING')
				AND NOT EXISTS(SELECT 1 FROM SCHEMA10.CHUNK_RECEIPTS) AND NOT EXISTS(SELECT 1 FROM SCHEMA10.TABLE_GENERATIONS)
				AND (SELECT COUNT(*) FROM DBA_TABLES WHERE OWNER='SCHEMA10')=6`))
		})
	}
	t.Run("R-T10_durable_owner", func(t *testing.T) {
		c := isolated(t, db, source, "DBARK_PERSIST")
		c.cli(t, 0, c.applyArgs("run")...)
		c.cli(t, 3, c.applyArgs("other")...)
		first := c.status(t)
		c.approveResume(t)
		db.Admin(t, c.sql("UPDATE SCHEMA10.MIGRATION_JOBS SET OWNER_RUN_ID='another'; COMMIT;"))
		c.cli(t, 7, "resume", "--run-dir", "run")
		db.Admin(t, c.sql("UPDATE SCHEMA10.MIGRATION_JOBS SET OWNER_RUN_ID='"+first.RunID+"'; COMMIT;"))
		c.resume(t, nil, false)
		if s := c.status(t); s.Target.CompletedChunks != 4 || s.Target.LoadedRows != 5 || s.RunID != first.RunID {
			t.Fatal(s)
		}
	})
	// Last in this disposable instance. Keep the same user, database,
	// objects and receipts and change only the live server role.
	t.Run("R-T08_standby", func(t *testing.T) {
		c := isolated(t, db, source, "DBARK_ROUTE")
		c.cli(t, 0, c.applyArgs("run")...)
		c.approveResume(t)
		c.status(t)
		db.Admin(t, "ALTER DATABASE MOUNT;\nALTER DATABASE STANDBY;\nALTER DATABASE OPEN FORCE;")
		db.AssertSQL(t, `EXISTS(SELECT 1 FROM V$INSTANCE WHERE MODE$='STANDBY' AND STATUS$='OPEN')
			AND (SELECT COUNT(*) FROM DBARK_ROUTE.CHUNK_RECEIPTS)=4`)
		c.cli(t, 3, "status", "--run-dir", "run")
		c.cli(t, 3, "resume", "--run-dir", "run")
	})
}

func TestOwnershipSQLServerDM8PriorRun(t *testing.T) {
	prev := os.Getenv("DBARK_V6_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_V6_ROOT to the previous v6 build")
	}
	checkPriorBinding(t, prev, 1)
}

func checkPriorBinding(t *testing.T, prev string, version int) {
	t.Helper()
	root, err := filepath.Abs(prev)
	if err != nil {
		t.Fatal(err)
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m := prepare(t, testkit.Binary(filepath.Join(root, "bin/dbark")), dsn, ca)
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.child16 (id int PRIMARY KEY, parent_id int,
 CONSTRAINT fk16 FOREIGN KEY(parent_id) REFERENCES dbo.empty8(id) ON UPDATE SET NULL)`)
	profile, err := filepath.Abs("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, profile, filepath.Join(root, "evidence/dm8/gateway/profile.json"), 1)
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	m.approve(t)
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	b, err := load.ReadBinding(m.file("run"))
	if err != nil || b.FormatVersion != version || len(b.Retired) != 0 {
		t.Fatalf("expected v%d recovery binding, got v%d (%v)", version, b.FormatVersion, err)
	}
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.bin = testkit.BuildTagged(t, "dbark", "dm8")
	m.cli(t, 0, "status", "--run-dir", "run")
	m.cli(t, 0, "resume", "--run-dir", "run")
	m.verify(t, 0)
	if version != 1 {
		return
	}

	// Reproduce a v1 crash after ADD CONSTRAINT committed but before
	// EXPECTED. The only physical ID recorded by that writer is the table's.
	var fkID string
	for _, o := range m.plan.Objects {
		if o.Name == "fk16" {
			fkID = o.StableID
		}
	}
	if fkID == "" {
		t.Fatal("missing legacy foreign key")
	}
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.DDL_STEPS S JOIN DBA_OBJECTS O
 ON S.PHYSICAL_ID=O.OBJECT_ID WHERE S.STEP_ID='`+fkID+`' AND O.OWNER='DBARK_PROBE'
 AND O.OBJECT_TYPE='TABLE' AND O.OBJECT_NAME='child16')`)
	dest.Admin(t, `UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='LOADING';
UPDATE DBARK_PROBE.DDL_STEPS SET STEP_STATE='PENDING' WHERE STEP_ID='`+fkID+`';
COMMIT;`)
	m.cli(t, 7, "resume", "--run-dir", "run")
	dest.Admin(t, `UPDATE DBARK_PROBE.DDL_STEPS SET STEP_STATE='INTENT' WHERE STEP_ID='`+fkID+`';
COMMIT;
ALTER TABLE DBARK_PROBE."child16" DISABLE CONSTRAINT "fk16";`)
	m.cli(t, 7, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+fkID+`' AND STEP_STATE='INTENT')`)
	dest.Admin(t, `ALTER TABLE DBARK_PROBE."child16" ENABLE CONSTRAINT "fk16";`)
	m.bin = testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	m.env = append(m.env, "DBARK_TEST_POINT=before_create_CONSTRAINT")
	m.cli(t, 0, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.DDL_STEPS S JOIN DBA_OBJECTS O
 ON S.PHYSICAL_ID=O.OBJECT_ID WHERE S.STEP_ID='`+fkID+`' AND S.STEP_STATE='EXPECTED'
 AND O.OWNER='DBARK_PROBE' AND O.OBJECT_TYPE='CONSTRAINT' AND O.OBJECT_NAME='fk16')`)
	m.verify(t, 0)
}
