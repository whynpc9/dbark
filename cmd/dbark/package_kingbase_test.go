//go:build kingbasees

package main_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

func TestKingbaseReleaseExcludesFaults(t *testing.T) {
	bin := testkit.BuildTagged(t, "dbark", "kingbasees")
	data, err := os.ReadFile(string(bin))
	if err != nil {
		t.Fatal(err)
	}
	for _, literal := range []string{"DBARK_TEST_POINT", "DBARK_TEST_PROXY", "DBARK_TEST_CHUNK", "DBARK_PAUSED", "DBARK_BATCH",
		"kb_before_table_receipt", "kb_before_table_commit", "after_setval", "wait_after_heap_block", "capture_short_cursor", "transfer_omit_tail", "transfer_abnormal_eof", "slow_append"} {
		if bytes.Contains(data, []byte(literal)) {
			t.Fatal("test-only injection in release", literal)
		}
	}
}

func TestKingbasePackage(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and KingbaseES")
	}
	db := pgSource25(t)
	db.SQL(t, `CREATE TABLE src.heap28(n int,memo text);
 INSERT INTO src.heap28 VALUES (1,'NEVER_LOG'),(1,'NEVER_LOG'),(NULL,NULL),(NULL,NULL),(8,''),(8,'');
 GRANT SELECT ON src.heap28 TO reader25;`)
	d := testkit.StartSQLTarget(t, "kingbasees")
	m := pgMigration(t, db, testkit.BuildTagged(t, "dbark", "kingbasees"), "dbark_probe", d.URL(), d.CAFile)
	m.pgInspectAll(t)
	m.plan = m.pgPlan(t, "approved", 0)
	kbPackage(t, d, m, "DROP SCHEMA src CASCADE;")
}

func kbPackage(t *testing.T, d testkit.SQLTarget, m *migration, drop string) {
	t.Helper()
	m.packageProof(t, drop, func(t *testing.T) {
		t.Helper()
		if kbSQL(t, d, `SELECT count(*) FROM pg_class WHERE relnamespace='dbark_probe'::regnamespace;`) != "0" {
			t.Fatal("altered target before authentication or resource checks")
		}
	})
	if got := kbSQL(t, d, `SELECT count(*),count(n),count(*) FILTER(WHERE memo='NEVER_LOG') FROM dbark_probe.heap28;`); got != "6|4|2" {
		t.Fatal("unexpected offline rows", got)
	}
	m.scanPilot(t)
}
