//go:build dm8

package main_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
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
	if got := m.db.SQL(t, `SELECT CONVERT(varchar(64),fraction),CONVERT(varchar(64),whole) FROM dbark8.dbo.check9 WHERE id=1`); got != "0.00000000000000000000000000000000000001 99999999999999999999999999999999999999" {
		t.Fatal("native source decimal fixture", got)
	}
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "security: {", "verification: {bucket_bits: 3}\nsecurity: {spool_dir: scratch, ", 1)
	// Two 32-byte records per sort page force non-power-of-two merge passes.
	m.yaml = strings.Replace(m.yaml, "limits: {", "limits: {memory_budget_bytes: 132608, ", 1)
	m.approve(t)

	sealed := m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 2, "verify", "--level", "sampled", "--run-dir", "run")
	loaded, err := load.Read(m.file("run"))
	if err != nil {
		t.Fatal(err)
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
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."check9" WHERE "id"=1
		AND TO_CHAR("fraction")='0.00000000000000000000000000000000000001')`)
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."check9" WHERE "id"=1
		AND TO_CHAR("whole")='99999999999999999999999999999999999999')`)

	for _, test := range []struct {
		name, change, restore string
		count                 int64
	}{
		{"extra outside source range", `INSERT INTO DBARK_PROBE."check9" ("id","label") VALUES (9000,'outside')`,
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
