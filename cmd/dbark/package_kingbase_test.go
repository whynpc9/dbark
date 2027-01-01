//go:build kingbasees

package main_test

import (
	"bytes"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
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
	var heap string
	for _, o := range m.plan.Tables() {
		if o.Name == "heap28" && o.Spool {
			heap = o.StableID
		}
	}
	if heap == "" {
		t.Fatal("no spooled heap")
	}
	first := m.exportPackage(t, "first")
	fault := *m
	fault.bin = testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults")
	fault.env = append(slices.Clone(m.env), "DBARK_TEST_POINT=after_package_seal")
	if fault.cli(t, 99, m.exportArgs("offline")...) != "" {
		t.Fatal("published unconfirmed seal")
	}
	before := exportFiles(t, m.file("offline"))
	m.hash = m.exportPackage(t, "offline")
	if first == m.hash || !maps.Equal(before, exportFiles(t, m.file("offline"))) {
		t.Fatal("seal retry changed authenticated files")
	}
	// Loading and verifying the package must survive removal of both
	// source credentials and the underlying tables.
	db.SQL(t, "DROP SCHEMA src CASCADE;")
	m.env[0] = "SRC8="
	if err := os.Remove(m.file("freeze.json")); err != nil {
		t.Fatal(err)
	}
	t.Run("authentication", func(t *testing.T) { m.rejectPackageChanges(t, heap, first) })
	const page = 6*32 + 28
	m.limitPackageScratch(t, m.file("offline"), page-1)
	m.cli(t, 3, m.importArgs("refused")...)
	if _, err := os.Stat(m.file("refused")); !os.IsNotExist(err) {
		t.Fatal("preflight started a run")
	}
	if kbSQL(t, d, `SELECT count(*) FROM pg_class WHERE relnamespace='dbark_probe'::regnamespace;`) != "0" {
		t.Fatal("altered target before authentication or resource checks")
	}
	m.limitPackageScratch(t, m.file("offline"), page)
	m.cli(t, 0, m.importArgs("run")...)
	m.cli(t, 0, "verify", "--run-dir", "run", "--package", "offline")
	var report verify.Report
	if err := artifact.Decode([]byte(readFile(t, m.file("run/verify.json"))), &report); err != nil || !report.ReadyForCutover || report.SourceProof != "sealed_independent_scan" || report.CaptureHash != m.hash || len(report.PackageHash) != 64 || report.Coverage.Matched != 3 {
		t.Fatal("missing independent offline proof", err)
	}
	if got := kbSQL(t, d, `SELECT count(*),count(n),count(*) FILTER(WHERE memo='NEVER_LOG') FROM dbark_probe.heap28;`); got != "6|4|2" {
		t.Fatal("unexpected offline rows", got)
	}
	m.scanPilot(t)
}
