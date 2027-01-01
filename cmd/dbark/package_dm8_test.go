//go:build dm8

package main_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func TestPackageSQLServerDM8PriorRun(t *testing.T) {
	prev := os.Getenv("DBARK_V7_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_V7_ROOT to the pre-package build")
	}
	checkPriorBinding(t, prev, 3)
}

func (m migration) importArgs(dir string) []string {
	return []string{"apply", "--package", "offline", "--expected-plan-hash", m.plan.PlanHash, "--expected-capture-hash", m.hash, "--run-dir", dir, "--yes"}
}

func (m migration) exportPackage(t *testing.T, name string) string {
	t.Helper()
	var h capture.Header
	if json.Unmarshal([]byte(m.cli(t, 0, m.exportArgs(name)...)), &h) != nil || h.PlanHash != m.plan.PlanHash || len(h.CaptureHash) != 64 || h.ReadyForCutover {
		t.Fatal("invalid package approval")
	}
	return h.CaptureHash
}

func TestPackageSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-package")
	}
	target := testkit.StartDM8(t)
	dsn, ca := target.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	fault := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.heap18 (n int CONSTRAINT df18 DEFAULT (708824913), memo varchar(40))
INSERT dbo.heap18 VALUES (4,'NEVER_LOG'),(4,'NEVER_LOG'),(4,'NEVER_LOG'),(NULL,NULL),(NULL,NULL),(8,'')
CREATE TABLE dbo.empty_heap18 (n int)`)
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	m.approve(t)
	var heap, keyed string
	for _, o := range m.plan.Tables() {
		if strings.HasPrefix(o.Name, "order") {
			keyed = o.StableID
		}
		if o.Name == "heap18" && o.Spool {
			heap = o.StableID
		}
	}
	if heap == "" || keyed == "" {
		t.Fatal("missing default table spool")
	}
	// A real process exit between a durable data rename and its table
	// marker must not create a usable package or a source cursor for a heap.
	partial := func(point, dir string) {
		t.Helper()
		stopped := *m
		stopped.bin = fault
		stopped.env = append(stopped.env, "DBARK_TEST_POINT="+point)
		stopped.cli(t, 99, stopped.exportArgs(dir)...)
		if _, err := os.Lstat(m.file(dir + "/manifest.dbk")); !os.IsNotExist(err) {
			t.Fatal("interrupted package sealed")
		}
	}
	partial("after_keyed_block", "changed")
	durable := m.file("changed/" + keyed + "-00000000.data")
	stable := readFile(t, durable)
	writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, "freeze 8", "freeze 18", 1)))
	m.cli(t, 7, m.exportArgs("changed")...)
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.cli(t, 3, m.exportArgs("changed")...)
	if readFile(t, durable) != stable {
		t.Fatal("changed epoch rewrote an approved block")
	}
	partial("after_keyed_block", "first")
	durable = m.file("first/" + keyed + "-00000000.data")
	stable = readFile(t, durable)
	firstHash := m.exportPackage(t, "first")
	if firstHash != m.exportPackage(t, "first") || stable != readFile(t, durable) {
		t.Fatal("retry changed the approval or re-exported a durable keyed range")
	}

	partial("after_heap_block", "export")
	m.hash = firstHash
	unsealed := m.importArgs("refused")
	unsealed[2] = "export"
	m.cli(t, 7, unsealed...)
	block := "export/" + heap + "-00000000.data"
	original := readFile(t, m.file(block))
	stopped := *m
	stopped.bin = fault
	stopped.env = append(stopped.env, "DBARK_TEST_POINT=after_package_seal")
	if stopped.cli(t, 99, stopped.exportArgs("export")...) != "" {
		t.Fatal("interrupted process returned an approval")
	}
	manifest := readFile(t, m.file("export/manifest.dbk"))
	m.hash = m.exportPackage(t, "export")
	if manifest != readFile(t, m.file("export/manifest.dbk")) {
		t.Fatal("recovery replaced the sealed package")
	}
	if m.hash == firstHash || original == readFile(t, m.file(block)) {
		t.Fatal("heap block reused across incomplete scans")
	}
	if err := os.Rename(m.file("export"), m.file("offline")); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(m.file("offline"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		m.safe(t, readFile(t, filepath.Join(m.dir, "offline", file.Name())))
	}
	m.db.SQL(t, `USE dbark8
DELETE FROM dbo.heap18
DROP TABLE dbo.empty8`)
	m.env = []string{"SRC8=", m.env[1]}
	m.yaml = strings.Replace(m.yaml, "dsn_env: SRC8, ", "", 1)
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	for _, file := range []string{"freeze.json", "approved", "inv.json", "review"} {
		if err := os.RemoveAll(m.file(file)); err != nil {
			t.Fatal(err)
		}
	}
	m.rejectPackageChanges(t, heap, firstHash)
	const page = 6*32 + 28
	m.limitPackageScratch(t, m.file("offline"), page-1)
	m.cli(t, 3, m.importArgs("refused")...)
	if _, err := os.Lstat(m.file("refused")); !os.IsNotExist(err) {
		t.Fatal("over-budget package started a run")
	}
	target.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_TABLES WHERE OWNER='DBARK_PROBE')`)
	m.limitPackageScratch(t, m.file("offline"), page)
	m.stopDDL(t, fault, "before_activation", m.importArgs("run")...)
	m.cli(t, 7, "resume", "--run-dir", "run", "--package", "first")
	m.cli(t, 0, "resume", "--run-dir", "run", "--package", "offline")
	// The six-row package fits exactly. A seventh target row must not
	// borrow space already occupied by the authenticated package.
	target.Admin(t, `INSERT INTO DBARK_PROBE."heap18" ("n") VALUES (99);
COMMIT;`)
	m.cli(t, 3, "verify", "--run-dir", "run", "--package", "offline")
	if failed := m.details(t, "run"); failed.ReadyForCutover || !slices.Contains(failed.Unverified, "verification_budget_exceeded") {
		t.Fatal("target sort ignored package bytes")
	}
	target.Admin(t, `DELETE FROM DBARK_PROBE."heap18" WHERE "n"=99;
COMMIT;`)
	firstReport := m.verifyPackage(t, "run")
	run, err := load.Read(m.file("run"))
	if err != nil || !run.ReadyForCutover || run.LoadedRows != 11 {
		t.Fatalf("offline run %v %d %s", err, run.LoadedRows, run.Status)
	}
	target.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."heap18")=6
        AND (SELECT COUNT(*) FROM DBARK_PROBE."heap18" WHERE "n"=4 AND "memo"='NEVER_LOG')=3
        AND (SELECT COUNT(*) FROM DBARK_PROBE."heap18" WHERE "n" IS NULL AND "memo" IS NULL)=2
        AND (SELECT COUNT(*) FROM DBARK_PROBE."empty_heap18")=0
        AND (SELECT COUNT(*) FROM DBARK_PROBE."order""line]s")=5`)

	other := testkit.StartDM8(t)
	dsn2, ca2 := other.Gateway(t)
	m.env = []string{"DST8=" + dsn2, "SRC8="}
	m.yaml = strings.Replace(m.yaml, ca, ca2, 1)
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.cli(t, 0, m.importArgs("second")...)
	second := m.verifyPackage(t, "second")
	if firstReport.RunID == second.RunID || m.details(t, "run").TargetIdentity == m.details(t, "second").TargetIdentity || firstReport.TargetIdentity == second.TargetIdentity ||
		firstReport.PackageHash != second.PackageHash || firstReport.Tables[0].Source.Digest == second.Tables[0].Source.Digest {
		t.Fatal("package, destination and per-run fingerprint were not separated")
	}
	other.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."heap18" WHERE "n"=4 AND "memo"='NEVER_LOG')=3`)

	// The source credentials and original schema are gone. Both secondary
	// scans must use the authenticated package, within the same disk budget.
	m.limitPackageScratch(t, m.file("offline"), page)
	other.Admin(t, `UPDATE DBARK_PROBE."order""line]s" SET "tag"='NEVER_LOG_CHANGED' WHERE "a]b"=-3;
UPDATE DBARK_PROBE."heap18" SET "n"=4,"memo"='NEVER_LOG' WHERE "n"=8;
COMMIT;`)
	m.cli(t, 6, "verify", "--run-dir", "second", "--package", "offline")
	raw := readFile(t, m.file("second/verify.json"))
	m.safe(t, raw)
	var failed verify.Report
	if artifact.Decode([]byte(raw), &failed) != nil || failed.Status != "BLOCKED" || failed.SourceProof != "sealed_independent_scan" || failed.PeakBytes != page {
		t.Fatal("invalid offline diagnosis")
	}
	var changed, extra, missing bool
	for _, table := range failed.Tables {
		for _, bucket := range table.Differences {
			for _, row := range bucket.Rows {
				switch table.ID {
				case keyed:
					changed = changed || row.Kind == "changed" && slices.Equal(row.Columns, []int{1})
				case heap:
					extra = extra || row.Kind == "multiplicity" && row.SourceRows == 3 && row.TargetRows == 4
					missing = missing || row.Kind == "missing_target" && row.SourceRows == 1 && row.TargetRows == 0
				}
			}
		}
	}
	if !changed || !extra || !missing {
		t.Fatal("failed to diagnose the sealed keyed and unkeyed rows")
	}
}

func (m migration) rejectPackageChanges(t *testing.T, heap, firstHash string) {
	t.Helper()
	refuse := func() {
		t.Helper()
		m.cli(t, 7, m.importArgs("refused")...)
		if _, err := os.Lstat(m.file("refused")); !os.IsNotExist(err) {
			t.Fatal("started a run before authentication")
		}
	}
	wrong := m
	wrong.hash = ""
	wrong.cli(t, 2, wrong.importArgs("refused")...)
	wrong.hash = firstHash
	wrong.cli(t, 7, wrong.importArgs("refused")...)
	wrong = m
	wrong.env = append(wrong.env, "KEY8="+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{88}, 32)))
	wrong.cli(t, 7, wrong.importArgs("refused")...)
	name := heap + "-00000002.data"
	file := m.file("offline/" + name)
	original := []byte(readFile(t, file))
	for _, replacement := range [][]byte{
		original[:len(original)-1],
		[]byte(readFile(t, m.file("first/"+name))),
		[]byte(readFile(t, m.file("offline/"+heap+"-00000000.data"))),
	} {
		writeFile(t, file, replacement)
		refuse()
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	refuse()
	if err := os.Symlink(m.file("first/"+name), file); err != nil {
		t.Fatal(err)
	}
	refuse()
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	writeFile(t, file, original)
	extra := m.file("offline/" + heap + "-10000000.data")
	writeFile(t, extra, original)
	refuse()
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	seal := m.file("offline/manifest.dbk")
	raw := []byte(readFile(t, seal))
	writeFile(t, seal, raw[:len(raw)/2])
	refuse()
	writeFile(t, seal, raw)
	writeFile(t, m.file("migration.yaml"), []byte(strings.Replace(m.yaml, "namespace: DBARK_PROBE", "namespace: OTHER", 1)))
	refuse()
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
}

func (m migration) verifyPackage(t *testing.T, dir string) verify.Report {
	t.Helper()
	m.cli(t, 0, "status", "--run-dir", dir)
	m.cli(t, 0, "verify", "--run-dir", dir, "--package", "offline")
	var doc verify.Report
	raw := readFile(t, m.file(dir+"/verify.json"))
	if artifact.Decode([]byte(raw), &doc) != nil || !doc.ReadyForCutover || doc.SourceProof != "sealed_independent_scan" ||
		len(doc.PackageHash) != 64 || doc.Fingerprints != "run_hmac_sha256_v1" || doc.CaptureHash != m.hash || len(doc.Tables) != 4 {
		t.Fatal("missing sealed evidence or unexpected report")
	}
	details := m.details(t, dir)
	for i, table := range details.Tables {
		if table.Source.Digest == doc.Tables[i].Source.Digest || strings.Contains(raw, table.Source.Digest) ||
			*table.Source != *table.Target || *doc.Tables[i].Source != *doc.Tables[i].Target {
			t.Fatal("unprotected or incorrect comparison")
		}
	}
	files, err := os.ReadDir(m.file(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		m.safe(t, readFile(t, filepath.Join(m.dir, dir, file.Name())))
	}
	return doc
}

// A regular capture stores only the heaps. The resumed load uses stable
// spool receipts, and final verification still checks the live freeze.
func TestPackageSQLServerDM8TableSpool(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-package")
	}
	target := testkit.StartDM8(t)
	dsn, ca := target.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	fault := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.spool18 (n int, flag bit, bytes18 varbinary(24))
INSERT dbo.spool18 VALUES (8,1,0x0001ff),(8,1,0x0001ff),(8,1,0x0001ff),(NULL,NULL,NULL),(9,0,0x)`)
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	m.approve(t)
	m.capture(t, "missing/approval.json", 7)
	if err := os.Mkdir(m.file("missing"), 0700); err != nil {
		t.Fatal(err)
	}
	m.capture(t, "missing/approval.json", 0)
	// Even an already published envelope cannot authorize a new load
	// after a header retry witnessed a break in its live source.
	published := readFile(t, m.file("missing/approval.json"))
	writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, `"writes_stopped":true`, `"writes_stopped":false`, 1)))
	m.capture(t, "missing/approval.json", 3)
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.capture(t, "missing/approval.json", 3)
	invalidated := m.applyArgs("invalidated")
	invalidated[slices.Index(invalidated, "--capture")+1] = "missing/approval.json"
	m.cli(t, 3, invalidated...)
	if _, err := os.Lstat(m.file("invalidated")); !os.IsNotExist(err) || published != readFile(t, m.file("missing/approval.json")) {
		t.Fatal("invalidated spool started a load or changed its existing approval")
	}
	stopped := *m
	stopped.bin = fault
	stopped.env = append(stopped.env, "DBARK_TEST_POINT=after_package_seal")
	stopped.capture(t, "interrupted.json", 99)
	writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, "freeze 8", "freeze 18", 1)))
	m.capture(t, "interrupted.json", 7)
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.capture(t, "interrupted.json", 3)
	if _, err := os.Lstat(m.file("interrupted.json")); !os.IsNotExist(err) {
		t.Fatal("recovered a table spool across a changed epoch")
	}
	stopped.capture(t, "capture.json", 99)
	sealed := m.capture(t, "capture.json", 0)
	if sealed.Archive == nil || sealed.Archive.Mode != "table_spool" {
		t.Fatal("expected automatic table spool")
	}
	originalHash := m.hash
	envelope := readFile(t, m.file("capture.json"))
	m.capture(t, "capture.json", 0)
	if m.hash != originalHash || readFile(t, m.file("capture.json")) != envelope {
		t.Fatal("header retry changed the table spool approval")
	}
	dir := m.file("scratch/tables-" + sealed.Archive.Folder)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 6 {
		t.Fatal("expected start, manifest, one table and three data blocks", err)
	}
	var block string
	for i, o := range m.plan.Tables() {
		if !o.Spool {
			continue
		}
		table := sealed.Tables[i]
		if len(table.Chunks) != 3 || table.Whole != nil || table.Rows != 5 {
			t.Fatal("invalid heap chunks")
		}
		for _, chunk := range table.Chunks {
			if chunk.After != nil || chunk.Through != nil {
				t.Fatal("spool invented a key")
			}
		}
		block = filepath.Join(dir, o.StableID+"-00000000.data")
	}
	data := readFile(t, block)
	writeFile(t, block, []byte("damaged"))
	m.capture(t, "capture.json", 7)
	m.cli(t, 7, m.applyArgs("refused")...)
	if readFile(t, block) != "damaged" {
		t.Fatal("silently replaced spool from live database")
	}
	writeFile(t, block, []byte(data))
	m.limitPackageScratch(t, dir, 5*32+28)
	m.stopDDL(t, fault, "before_activation", m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 0, "resume", "--run-dir", "run")
	m.cli(t, 0, "verify", "--run-dir", "run")
	target.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."spool18")=5
        AND (SELECT COUNT(*) FROM DBARK_PROBE."spool18" WHERE "n"=8 AND "flag"=1 AND RAWTOHEX("bytes18")='0001FF')=3`)
	m.db.SQL(t, `INSERT dbark8.dbo.spool18 (n) VALUES (99)`)
	m.cli(t, 3, "verify", "--run-dir", "run")
	if failed := m.details(t, "run"); failed.ReadyForCutover || !slices.Contains(failed.Unverified, "verification_budget_exceeded") {
		t.Fatal("live source sort ignored table spool bytes")
	}
	m.db.SQL(t, `DELETE FROM dbark8.dbo.spool18 WHERE n=99`)
	// The independent count had already exposed the extra row before
	// the sort exhausted its budget. Keep both pieces of evidence.
	before := readFile(t, m.file("run/verify.json"))
	if _, err := os.Stat(m.file("run/source-interrupted")); err != nil ||
		m.cli(t, 3, "verify", "--run-dir", "run") != "" || before != readFile(t, m.file("run/verify.json")) {
		t.Fatal("restoring the row count allowed another comparison")
	}
	// A separate run can finish its comparison and report a same-count
	// content change in a live table with an intact spool.
	fresh := isolated(t, target, m, "DBARK_SPOOL_VERIFY")
	fresh.cli(t, 0, fresh.applyArgs("run")...)
	fresh.approveResume(t)
	m.db.SQL(t, `UPDATE dbark8.dbo.spool18 SET n=10 WHERE n=9`)
	fresh.cli(t, 6, "verify", "--run-dir", "run")
	report := fresh.details(t, "run")
	if report.ReadyForCutover || report.Status != "BLOCKED" || report.SourceProof != "independent_scan" || report.PackageHash != fresh.sealed.PackageHash() {
		t.Fatal("missed source drift")
	}
	m.db.SQL(t, `UPDATE dbark8.dbo.spool18 SET n=9 WHERE n=10`)
	fresh.cli(t, 3, "verify", "--run-dir", "run")
}

func TestPackageSQLServerDM8ExplicitGeneration(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-package")
	}
	target := testkit.StartDM8(t)
	dsn, ca := target.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA heaps
GO
CREATE TABLE heaps.stamps17 (id int IDENTITY(10,1) NOT NULL, tag int NOT NULL, CONSTRAINT uq17 UNIQUE (id))
INSERT heaps.stamps17 VALUES (1),(1),(2),(2),(2)`)
	m.planDirect(t, true)
	m.hash = m.exportPackage(t, "offline")
	m.env = []string{"SRC8=", m.env[1]}
	if err := os.Remove(m.file("freeze.json")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 0, m.importArgs("run")...)
	m.cli(t, 0, "verify", "--run-dir", "run", "--package", "offline")
	report := m.details(t, "run")
	if !report.ReadyForCutover || report.SourceProof != "sealed_independent_scan" ||
		len(report.Generators) != 1 || !report.Generators[0].ContinuationMatches || report.Generators[0].TrialValues != 0 {
		t.Fatal("lost sealed generator on offline generation")
	}
	target.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."stamps17")=5 AND (SELECT MAX("id") FROM DBARK_PROBE."stamps17")=14`)
}
