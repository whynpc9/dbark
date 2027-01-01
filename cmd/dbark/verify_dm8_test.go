//go:build dm8

package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target/dm8"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/value"
	"github.com/whynpc9/dbark/internal/verify"
)

func (m migration) verify(t *testing.T, code int) verify.Report {
	t.Helper()
	m.cli(t, code, "verify", "--level", "full", "--run-dir", "run")
	doc := readFile(t, m.file("run/verify.json"))
	m.safe(t, doc)
	var r verify.Report
	if artifact.Decode([]byte(doc), &r) != nil || r.RunID == "" || r.PlanHash != m.plan.PlanHash || r.CaptureHash != m.hash ||
		r.ReadyForCutover != (code == 0) || r.EvidenceLevel != m.plan.Policy.Consistency || r.BucketBits != m.plan.Verification.BucketBits {
		t.Fatal("invalid verification report")
	}
	run, err := load.Read(m.file("run"))
	if err != nil || run.Status != r.Status || run.RunID != r.RunID || run.ReadyForCutover != r.ReadyForCutover || run.IdentityHash != r.IdentityHash {
		t.Fatal("run state does not match report")
	}
	if files, err := os.ReadDir(m.file("scratch")); err != nil || len(files) != 0 {
		t.Fatal("unexpected temporary files", err)
	}
	return r
}

func (m migration) details(t *testing.T, dir string) verify.Report {
	t.Helper()
	run, err := load.Read(m.file(dir))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := verify.ReadDetails(m.file(dir), "KEY8", run)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestVerifySQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-verify")
	}
	dest := testkit.StartDM8(t)
	dsn, root := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, root)
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.check9 (id int NOT NULL PRIMARY KEY,
	label nvarchar(20) COLLATE Latin1_General_100_CI_AI_SC, fraction decimal(38,38), whole numeric(38,0))
INSERT INTO dbo.check9 VALUES
	(1,N'A',CAST('0.00000000000000000000000000000000000001' AS decimal(38,38)),99999999999999999999999999999999999999)
INSERT INTO dbo.check9 VALUES
	(2,N'a',-0.01,-99999999999999999999999999999999999999),
	(3,N'X',NULL,NULL),(4,N'é',0,0),(5,N'é  ',0.1,3)`)
	if got := m.db.SQL(t, `SELECT COUNT_BIG(*) FROM dbark8.dbo.check9 WHERE label=N'a'`); got != "2" {
		t.Fatal("source collation fixture")
	}
	// V02: ties under CI_AI use descending id, whereas DM8 places the
	// uppercase label first. Neither order is a portable verification key.
	if got := m.db.SQL(t, `SELECT TOP(1) id FROM dbark8.dbo.check9 WHERE id IN (1,2) ORDER BY label, id DESC`); got != "2" {
		t.Fatal("expected the lowercase row first in SQL Server")
	}
	if got := m.db.SQL(t, `SELECT CONVERT(varchar(64),fraction),CONVERT(varchar(64),whole) FROM dbark8.dbo.check9 WHERE id=1`); got != "0.00000000000000000000000000000000000001 99999999999999999999999999999999999999" {
		t.Fatal("native source decimal fixture", got)
	}
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "security: {", "verification: {bucket_bits: 3}\nsecurity: {spool_dir: scratch, ", 1)
	// Two 32-byte records per sort page force non-power-of-two merge passes.
	m.yaml = strings.Replace(m.yaml, "limits: {", "limits: {sort_memory_bytes: 132608, ", 1)
	m.approve(t)

	sealed := m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 2, "verify", "--level", "sampled", "--run-dir", "run")
	m.cli(t, 2, "verify", "--level", "full", "--level", "sampled", "--run-dir", "run")
	writeFile(t, m.file("weakened.yaml"), []byte(strings.Replace(m.yaml, "verification: {", "verification: {level: sampled, ", 1)))
	m.cli(t, 7, "verify", "--level", "sampled", "--config", "weakened.yaml", "--run-dir", "run")
	loaded, err := load.Read(m.file("run"))
	if err != nil || loaded.Status != "DATA_LOADED" {
		t.Fatal("a runtime override changed the run", err)
	}
	t.Run("preserve unrelated output", func(t *testing.T) {
		path := m.file("run/verify.json")
		writeFile(t, path, []byte("unrelated"))
		m.cli(t, 7, "verify", "--run-dir", "run")
		if readFile(t, path) != "unrelated" {
			t.Fatal("overwrote another document")
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("local identity cannot take over", func(t *testing.T) {
		fake := loaded
		fake.RunID = "OTHER"
		fake.IdentityHash, err = artifact.Hash(fake.Identity)
		if err != nil {
			t.Fatal(err)
		}
		if err := artifact.ReplaceJSON(m.file("run/run.json"), fake); err != nil {
			t.Fatal(err)
		}
		m.cli(t, 7, "verify", "--run-dir", "run", "--level", "full")
		dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.MIGRATION_JOBS WHERE JOB_STATE='DATA_LOADED')`)
		if err := artifact.ReplaceJSON(m.file("run/run.json"), loaded); err != nil {
			t.Fatal(err)
		}
	})
	r := m.verify(t, 0)
	if r.Status != "READY_FOR_CUTOVER" || r.Coverage.Matched != 3 || r.Coverage.Scanned != 3 || r.PeakBytes != 488 ||
		r.Constraints != "validated" || len(r.Unverified) > 0 || len(r.Pending) == 0 || len(r.Tables) != 3 {
		t.Fatalf("incomplete full verification, coverage=%+v peak=%d", r.Coverage, r.PeakBytes)
	}
	index := -1
	for i, o := range m.plan.Objects {
		if o.Name == "check9" {
			index = i
		}
		table := r.Tables[i]
		n := int64(5)
		if o.Name == "empty8" {
			n = 0
		}
		if table.ID != o.StableID || !table.TargetShape.Receipts || !table.TargetShape.Constraints || !table.TargetShape.Matches ||
			table.Source == nil || table.Target == nil || table.Source.Scanned != n || table.Source.ExactCount != n ||
			len(table.Source.Digest) != 64 || *table.Source != *table.Target || !table.CaptureMatched || len(table.Differences) != 0 {
			t.Fatal("incorrect full scan evidence", i)
		}
	}
	if index < 0 {
		t.Fatal("missing table")
	}
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.MIGRATION_JOBS WHERE JOB_STATE='READY_FOR_CUTOVER')`)
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."check9" WHERE "label"='a')=1`)
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM (
	    SELECT "id",ROW_NUMBER() OVER (ORDER BY "label","id" DESC) AS rn FROM DBARK_PROBE."check9" WHERE "id" IN (1,2)
	) q WHERE rn=1 AND "id"=1)`)
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."check9" WHERE "id"=1
		AND TO_CHAR("fraction")='0.00000000000000000000000000000000000001')`)
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."check9" WHERE "id"=1
		AND TO_CHAR("whole")='99999999999999999999999999999999999999')`)

	for _, test := range []struct {
		name, change, restore string
		count                 int64
	}{
		{"extra outside source range", `INSERT INTO DBARK_PROBE."check9" ("id","label") VALUES (9000,'NEVER_LOG_DIAG')`,
			`DELETE FROM DBARK_PROBE."check9" WHERE "id"=9000`, 6},
		{"missing row", `DELETE FROM DBARK_PROBE."check9" WHERE "id"=3`,
			`INSERT INTO DBARK_PROBE."check9" ("id","label") VALUES (3,'X')`, 4},
		{"same count changed case", `UPDATE DBARK_PROBE."check9" SET "label"='a' WHERE "id"=1`,
			`UPDATE DBARK_PROBE."check9" SET "label"='A' WHERE "id"=1`, 5},
		{"same count trimmed spaces", `UPDATE DBARK_PROBE."check9" SET "label"='é' WHERE "id"=5`,
			`UPDATE DBARK_PROBE."check9" SET "label"='é  ' WHERE "id"=5`, 5},
	} {
		t.Run(test.name, func(t *testing.T) {
			dest.Admin(t, test.change+";\nCOMMIT;")
			defer dest.Admin(t, test.restore+";\nCOMMIT;")
			damaged := m.verify(t, 6)
			diff := damaged.Tables[index]
			if damaged.Status != "BLOCKED" || !diff.TargetShape.Receipts || diff.Source.ExactCount != 5 ||
				diff.Target.ExactCount != test.count || diff.Target.Scanned != test.count ||
				diff.Source.Digest == diff.Target.Digest || len(diff.Differences) == 0 ||
				!slices.Contains(diff.Problems, "content_mismatch") {
				t.Fatal("undetected target damage")
			}
			if diff.Diagnosis != "integer_primary_key" || diff.Truncated {
				t.Fatal("missing key proof")
			}
			var fingerprint string
			for _, bucket := range diff.Differences {
				if len(bucket.Rows) != 1 || bucket.ID != nil || len(bucket.Fingerprint) != 64 {
					t.Fatal("missing or unsafe bucket details")
				}
				row := bucket.Rows[0]
				if len(row.Fingerprint) != 64 || fingerprint != "" && fingerprint != row.Fingerprint {
					t.Fatal("failed to pair changed key")
				}
				fingerprint = row.Fingerprint
				if test.count == 6 && (row.Kind != "extra_target" || row.SourceRows != 0 || row.TargetRows != 1) ||
					test.count == 4 && (row.Kind != "missing_target" || row.SourceRows != 1 || row.TargetRows != 0) ||
					test.count == 5 && (row.Kind != "changed" || !slices.Equal(row.Columns, []int{2})) {
					t.Fatal("incorrect diagnosis")
				}
			}
			details := func() verify.Details {
				t.Helper()
				d, err := verify.ReadDiagnostics(m.file("run"), "KEY8", loaded)
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			if len(details().Values) != 0 {
				t.Fatal("unauthorized values")
			}
			if test.count == 6 {
				m.cli(t, 6, "verify", "--run-dir", "run", "--diagnostic-values")
				m.safe(t, readFile(t, m.file("run/verify.json")))
				path := m.file("run/verify-details.enc")
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0600 || strings.Contains(readFile(t, path), "NEVER_LOG_DIAG") {
					t.Fatal("unsafe diagnostic file")
				}
				d := details()
				if len(d.Values) != 1 || d.Values[0].Fingerprint != fingerprint || d.Values[0].Source != nil || !bytes.Contains(d.Values[0].Target, []byte("NEVER_LOG_DIAG")) {
					t.Fatal("authorized diagnosis did not match the affected row")
				}
				m.verify(t, 6)
				if len(details().Values) != 0 {
					t.Fatal("stale values from previous authorization")
				}
				t.Run("change during diagnosis", func(t *testing.T) {
					m.checkChangedReread(t, dest, sealed, index)
				})
			}
			dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.MIGRATION_JOBS WHERE JOB_STATE='BLOCKED')`)
		})
	}
	t.Run("budget stops before approval", func(t *testing.T) {
		writeFile(t, m.file("migration.yaml"), []byte(strings.Replace(m.yaml, "limits: {", "limits: {temp_disk_budget_bytes: 487, ", 1)))
		defer writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
		failed := m.verify(t, 3)
		if failed.ReadyForCutover || failed.Status != "BLOCKED" || failed.PeakBytes > 487 ||
			!slices.Contains(failed.Unverified, "verification_budget_exceeded") {
			t.Fatal("ignored disk limit")
		}
		dest.AssertSQL(t, `NOT EXISTS (SELECT 1 FROM DBARK_PROBE.MIGRATION_JOBS WHERE JOB_STATE='READY_FOR_CUTOVER')`)
	})
	if got := m.verify(t, 0); got.Tables[index].Target.Digest != r.Tables[index].Target.Digest {
		t.Fatal("changed digest on recheck")
	}
	t.Run("identical content with damaged transfer evidence", func(t *testing.T) {
		chunk := sealed.Tables[index].Chunks[0]
		dest.Admin(t, `UPDATE DBARK_PROBE.CHUNK_RECEIPTS SET DATA_DIGEST=NULL WHERE CHUNK_ID='`+chunk.ID+`';
COMMIT;`)
		bad := m.verify(t, 6).Tables[index]
		if bad.TargetShape.Receipts || *bad.Source != *bad.Target || !slices.Contains(bad.Problems, "transfer_incomplete") {
			t.Fatal("content equality cannot replace a missing receipt")
		}
		dest.Admin(t, `UPDATE DBARK_PROBE.CHUNK_RECEIPTS SET DATA_DIGEST='`+chunk.Digest+`' WHERE CHUNK_ID='`+chunk.ID+`';
COMMIT;`)
	})
	t.Run("unapproved table", func(t *testing.T) {
		dest.Admin(t, `CREATE TABLE DBARK_PROBE.EXTRA (ID INT);`)
		if m.verify(t, 6).Coverage.ExactTargetScope {
			t.Fatal("missed extra table")
		}
		dest.Admin(t, `DROP TABLE DBARK_PROBE.EXTRA;`)
	})
	t.Run("missing primary key", func(t *testing.T) {
		dest.Admin(t, `ALTER TABLE DBARK_PROBE."check9" DROP PRIMARY KEY;`)
		got := m.verify(t, 6)
		if got.Constraints != "failed" || got.Tables[index].TargetShape.Constraints {
			t.Fatal("missing primary key went unnoticed")
		}
		dest.Admin(t, `ALTER TABLE DBARK_PROBE."check9" ADD PRIMARY KEY ("id");`)
	})
	m.verify(t, 0)
	t.Run("target schema changed", func(t *testing.T) {
		dest.Admin(t, `ALTER TABLE DBARK_PROBE."check9" ADD EXTRA INT;`)
		if m.verify(t, 6).Tables[index].TargetShape.Matches {
			t.Fatal("missed changed shape")
		}
		dest.Admin(t, `ALTER TABLE DBARK_PROBE."check9" DROP COLUMN EXTRA;`)
	})
	t.Run("matching edits still violate source epoch", func(t *testing.T) {
		m.db.SQL(t, `USE dbark8
UPDATE dbo.check9 SET label=N'changed' WHERE id=3`)
		dest.Admin(t, `UPDATE DBARK_PROBE."check9" SET "label"='changed' WHERE "id"=3;
COMMIT;`)
		changed := m.verify(t, 6).Tables[index]
		if changed.Source.Digest != changed.Target.Digest || changed.CaptureMatched ||
			!slices.Contains(changed.Problems, "source_changed_since_capture") {
			t.Fatal("lost source proof")
		}
		m.db.SQL(t, `USE dbark8
UPDATE dbo.check9 SET label=N'X' WHERE id=3`)
		dest.Admin(t, `UPDATE DBARK_PROBE."check9" SET "label"='X' WHERE "id"=3;
COMMIT;`)
		m.cli(t, 3, "verify", "--run-dir", "run")
	})
}

type changingTarget struct {
	verify.Target
	change func()
}

func (d changingTarget) ScanByKey(ctx context.Context, o plan.Entry, visit func([]any) error) error {
	d.change()
	return d.Target.ScanByKey(ctx, o, visit)
}

// Change the persisted row after both primary scans and the second COUNT.
// Matching row counts cannot make the newly observed values trustworthy.
func (m migration) checkChangedReread(t *testing.T, db testkit.DM8, sealed capture.Manifest, index int) {
	for _, entry := range m.env {
		name, v, _ := strings.Cut(entry, "=")
		t.Setenv(name, v)
	}
	cfg, err := config.Load(m.file("migration.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := m.file("run")
	run, err := load.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	src, err := capture.OpenRun(ctx, cfg, m.plan, m.file("freeze.json"), dir, sealed.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := dm8.OpenVerifier(ctx, cfg.Target, src.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	changed := false
	testTarget := changingTarget{dst, func() {
		db.Admin(t, `UPDATE DBARK_PROBE."check9" SET "label"='NEVER_LOG_CHANGED' WHERE "id"=9000;
COMMIT;`)
		changed = true
	}}
	report, err := verify.Execute(ctx, dir, run, cfg, src, sealed, testTarget, verify.Options{DiagnosticValues: true})
	if !changed || !errors.Is(err, verify.ErrMismatch) || report.Status != "BLOCKED" {
		t.Fatal("reread drift was not blocked", err)
	}
	doc, err := verify.ReadDiagnostics(dir, "KEY8", run)
	if err != nil || len(doc.Values) != 0 || len(doc.Tables) <= index || !slices.Contains(doc.Tables[index].Problems, "diagnosis_incomplete") ||
		len(doc.Tables[index].Differences) != 1 || len(doc.Tables[index].Differences[0].Rows) != 0 {
		t.Fatal("published partial rows or lost the original mismatch", err)
	}
}

// V14. Rehearsal results must agree in the command, report, cache and
// authoritative target, including after a rerun with the default flags.
func TestVerifySQLServerDM8Sampled(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-verify")
	}
	dest := testkit.StartDM8(t)
	dsn, root := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, root)
	fullHash := m.plan.PlanHash
	m.db.SQL(t, `INSERT dbark8.dbo.empty8 (id)
SELECT TOP (32) ROW_NUMBER() OVER (ORDER BY object_id) FROM dbark8.sys.all_objects ORDER BY object_id`)
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "security: {", "verification: {level: sampled}\nsecurity: {spool_dir: scratch, ", 1)
	m.approve(t)
	if m.plan.PlanHash == fullHash || m.plan.Verification.Level != "sampled" {
		t.Fatal("sample not approved")
	}
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 2, "verify", "--run-dir", "run", "--level", "full")
	// Choose an actual omitted source row and replacement, using the first
	// digest byte independently of the sample selector for these 8-bit buckets.
	index := -1
	for i, o := range m.plan.Tables() {
		if o.Name == "empty8" {
			index = i
		}
	}
	if index < 0 || m.plan.Verification.BucketBits != 8 {
		t.Fatal("missing rehearsal fixture")
	}
	o := m.plan.Tables()[index]
	enc, err := value.New(o.StableID, m.plan.Rules, o.Columns)
	if err != nil {
		t.Fatal(err)
	}
	bucket := func(id int) byte {
		h, err := enc.RowHash([]any{int64(id)})
		if err != nil {
			t.Fatal(err)
		}
		return h[0]
	}
	in, out, replacement := 1, 0, 0
	for i := 2; i <= 32; i++ {
		if bucket(i) < bucket(in) {
			in = i
		}
	}
	for i := 1; i <= 32; i++ {
		if bucket(i)%16 != bucket(in)%16 {
			out = i
			break
		}
	}
	for i := 1000; i < 1100; i++ {
		if bucket(i)%16 != bucket(in)%16 {
			replacement = i
			break
		}
	}
	if out == 0 || replacement == 0 {
		t.Fatal("expected a strict subset")
	}
	move := func(from, to int) {
		dest.Admin(t, `UPDATE DBARK_PROBE."empty8" SET "id"=`+strconv.Itoa(to)+` WHERE "id"=`+strconv.Itoa(from)+`;
COMMIT;`)
		dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."empty8" WHERE "id"=`+strconv.Itoa(to)+`)`)
	}
	for _, flags := range [][]string{{"--level", "sampled"}, nil} {
		var result struct {
			Status, Conclusion, Level string
			Ready                     bool `json:"ready_for_cutover"`
			Complete                  bool `json:"scope_complete"`
		}
		if json.Unmarshal([]byte(m.cli(t, 0, append([]string{"verify", "--run-dir", "run"}, flags...)...)), &result) != nil || result.Status != "SAMPLED" || result.Level != "sampled" || result.Conclusion != "sampled" || result.Ready || result.Complete {
			t.Fatal("sample promoted to acceptance")
		}
		report := m.details(t, "run")
		if report.Status != "SAMPLED" || report.ReadyForCutover || report.ScopeComplete || !slices.Contains(report.Unverified, "full_content_not_compared") {
			t.Fatal("unsafe sample report")
		}
		for _, table := range report.Tables {
			if table.Sample == nil || table.Sample.SourceRows != table.Sample.TargetRows || table.Source.ExactCount != table.Source.Scanned || table.Source.Scanned > 0 && table.Sample.SourceRows == 0 {
				t.Fatal("sample coverage missing")
			}
		}
		status := (recoveryCase{migration: m}).status(t)
		if status.Status != "SAMPLED" || status.ReadyForCutover || len(status.Differences) != 0 {
			t.Fatal("unsafe sampled target state")
		}
		dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.MIGRATION_JOBS WHERE JOB_STATE='SAMPLED')`)
		if len(flags) != 0 {
			move(out, replacement)
		}
	}
	// The second rehearsal missed the out-of-sample change. Removing a
	// selected row without changing the exact count must still fail.
	move(in, out)
	m.cli(t, 6, "verify", "--run-dir", "run")
	bad := m.details(t, "run").Tables[index]
	if bad.Source.ExactCount != 32 || bad.Target.ExactCount != 32 || bad.Sample.SourceRows != bad.Sample.TargetRows+1 ||
		len(bad.Differences) != 1 || len(bad.Differences[0].Rows) != 1 || bad.Differences[0].Rows[0].Kind != "missing_target" {
		t.Fatal("no diagnosis of sampled change")
	}
	move(out, in)
	move(replacement, out)
	dest.Admin(t, `INSERT INTO DBARK_PROBE."empty8" VALUES (9000);
COMMIT;`)
	m.cli(t, 6, "verify", "--run-dir", "run")
	if r := m.details(t, "run"); r.ReadyForCutover || r.Status != "BLOCKED" || r.Level != "sampled" || r.Tables[index].Sample.Method != "all_buckets_count_mismatch" {
		t.Fatal("rehearsal ignored an extra row")
	}
}
