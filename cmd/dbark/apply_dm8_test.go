//go:build dm8

package main_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

func (m migration) applyArgs(dir string) []string {
	return []string{"apply", "--plan", "approved/plan.json", "--expected-plan-hash", m.plan.PlanHash,
		"--capture", "capture.json", "--expected-capture-hash", m.hash, "--run-dir", dir, "--yes"}
}

// Start two controllers with separate local directories. Both see the
// same approved inputs. Exactly one may enter the empty destination.
func (m migration) compete(t *testing.T) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	first := exec.CommandContext(ctx, string(m.bin), m.applyArgs("run1")...)
	var out, log bytes.Buffer
	first.Dir, first.Env = m.dir, append(os.Environ(), m.env...)
	first.Stdout, first.Stderr = &out, &log
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	second := m.bin.RunIn(t, m.dir, m.env, m.applyArgs("run2")...)
	err := first.Wait()
	m.safe(t, out.String()+log.String()+second.Stdout+second.Stderr)
	switch {
	case err == nil && second.Code == 3:
		return "run1", out.String()
	case first.ProcessState.ExitCode() == 3 && second.Code == 0:
		return "run2", second.Stdout
	default:
		t.Fatalf("competing apply exit codes %d, %d", first.ProcessState.ExitCode(), second.Code)
		return "", ""
	}
}

func TestApplySQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-transfer")
	}
	dest := testkit.StartDM8(t)
	dsn, root := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, root)
	sealed := m.capture(t, "capture.json", 0)
	args := m.applyArgs("refused")
	m.cli(t, 2, args[:len(args)-1]...)
	args[4] = "wrong"
	m.cli(t, 7, args...)
	args = m.applyArgs("refused")
	args[8] = "wrong"
	m.cli(t, 7, args...)
	badKey := *m
	badKey.env = append([]string{"KEY8=invalid"}, m.env...)
	badKey.cli(t, 7, m.applyArgs("refused")...)
	// A correctly hashed blocked plan must be rejected before reading the
	// capture, even with an explicit confirmation.
	writeFile(t, m.file("unverified.yaml"), []byte(`format_version: 1
source: {kind: sqlserver, dsn_env: SRC8, schemas: [dbo]}
target: {kind: dm8, dsn_env: DST8, namespace: DBARK_PROBE}
`))
	blocked := m.cli(t, 3, "plan", "--config", "unverified.yaml", "--inventory", "inv.json", "--out", "blocked")
	var summary struct {
		Hash string `json:"plan_hash"`
	}
	if json.Unmarshal([]byte(blocked), &summary) != nil || summary.Hash == "" {
		t.Fatal("missing blocked plan")
	}
	args = m.applyArgs("refused")
	args[2], args[4] = "blocked/plan.json", summary.Hash
	m.cli(t, 3, args...)
	writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, "freeze 8", "different epoch", 1)))
	m.cli(t, 7, m.applyArgs("refused")...)
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	if _, err := os.Stat(m.file("refused")); !os.IsNotExist(err) {
		t.Fatal("created a run without approval")
	}

	// Exercise a pre-existing object without giving the migration permission
	// to destroy it. Only the test fixture removes its own conflict.
	dest.Admin(t, `CREATE TABLE DBARK_PROBE.SENTINEL (ID INT);
INSERT INTO DBARK_PROBE.SENTINEL VALUES (41);
COMMIT;`)
	m.cli(t, 3, m.applyArgs("conflict")...)
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.SENTINEL WHERE ID=41)
        AND NOT EXISTS (SELECT 1 FROM DBA_TABLES WHERE OWNER='DBARK_PROBE' AND TABLE_NAME='MIGRATION_JOBS')`)
	dest.Admin(t, "DROP TABLE DBARK_PROBE.SENTINEL;")
	tuned := strings.Replace(m.yaml, "workers: 2, batch_rows: 2", "workers: 3, batch_rows: 1", 1)
	writeFile(t, m.file("migration.yaml"), []byte(tuned))
	dir, out := m.compete(t)
	data := readFile(t, m.file(dir+"/run.json"))
	m.safe(t, data)
	var run load.Run
	if artifact.Decode([]byte(data), &run) != nil || run.Status != "DATA_LOADED" || run.ReadyForCutover || run.RunID == "" ||
		run.AttemptID == "" || run.RunID == run.AttemptID || run.PlanHash != m.plan.PlanHash || run.CaptureHash != m.hash ||
		run.CompletedChunks != 4 || run.LoadedRows != 5 || run.Workers != 3 || run.BatchRows != 1 || len(run.Tables) != 2 ||
		!strings.Contains(out, run.RunID) || !strings.Contains(out, "DATA_LOADED") || !json.Valid([]byte(out)) {
		t.Fatal("incorrect run manifest")
	}
	if sha, err := artifact.Hash(run.Identity); err != nil || run.IdentityHash != sha {
		t.Fatal("run identity not bound")
	}
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBA_TABLES WHERE OWNER='DBARK_PROBE')=7
        AND EXISTS (SELECT 1 FROM DBARK_PROBE.MIGRATION_JOBS WHERE JOB_STATE='DATA_LOADED' AND OWNER_RUN_ID='`+run.RunID+`'
            AND PLAN_HASH='`+m.plan.PlanHash+`' AND CAPTURE_HASH='`+m.hash+`')
        AND (SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS WHERE STEP_STATE='EXPECTED')=2
        AND (SELECT COUNT(*) FROM DBARK_PROBE.TABLE_GENERATIONS WHERE LOAD_STATE='DATA_LOADED' AND GENERATION_NO=1)=2
        AND (SELECT COUNT(*) FROM DBARK_PROBE.CHUNK_RECEIPTS WHERE COMPLETED=1 AND CLAIM_XID=FINAL_XID AND CLAIM_SID=FINAL_SID)=4
        AND (SELECT COUNT(*) FROM DBARK_PROBE.TABLE_RECEIPTS WHERE ROW_QTY=0 AND CHUNK_QTY=1)=1
        AND (SELECT COUNT(*) FROM DBARK_PROBE.TABLE_RECEIPTS WHERE ROW_QTY=5 AND CHUNK_QTY=3)=1`)
	for i, table := range sealed.Tables {
		for _, c := range table.Chunks {
			w, err := run.Identity.Work(m.plan.Objects[i], run.Tables[i], c)
			if err != nil {
				t.Fatal(err)
			}
			dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.CHUNK_RECEIPTS
                WHERE RUN_ID='`+run.RunID+`' AND TABLE_ID='`+table.ID+`' AND GENERATION_NO=1
                AND PLAN_HASH='`+m.plan.PlanHash+`' AND CAPTURE_HASH='`+m.hash+`'
                AND CHUNK_ID='`+c.ID+`' AND DESCRIPTOR_HASH='`+w.Key.Descriptor+`' AND DATA_DIGEST='`+c.Digest+`')`)
		}
	}
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."empty8")=0
        AND (SELECT COUNT(*) FROM DBARK_PROBE."order""line]s")=5
        AND EXISTS (SELECT 1 FROM DBARK_PROBE."order""line]s" WHERE "a]b"=-9223372036854775808
            AND "tag"='中文🧪  ' AND LENGTHB("tag")=12 AND "code"=255 AND "small"=-32768 AND "n"=-2147483648
            AND "note"='NEVER_LOG' AND "nfixed"='中   ' AND "fixed"='Ab  '
            AND TO_CHAR("amount")='-123456789012345678901234567890.12345678')
        AND EXISTS (SELECT 1 FROM DBARK_PROBE."order""line]s" WHERE "a]b"=-3 AND "tag" IS NOT NULL AND "tag"=''
            AND "note" IS NOT NULL AND "note"='' AND "code" IS NULL AND "amount"=1.00000001)
        AND EXISTS (SELECT 1 FROM DBARK_PROBE."order""line]s" WHERE "a]b"=0 AND "tag" IS NULL AND "note" IS NULL
            AND "amount" IS NULL AND "nfixed" IS NULL AND "code"=0 AND "small"=32767 AND "n"=2147483647)
        AND EXISTS (SELECT 1 FROM DBARK_PROBE."order""line]s" WHERE "a]b"=9007199254740993 AND "tag"='four')
        AND EXISTS (SELECT 1 FROM DBARK_PROBE."order""line]s" WHERE "a]b"=9223372036854775807 AND "amount"=19.99)`)
	m.cli(t, 3, m.applyArgs("reapply")...)
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."order""line]s")=5
        AND (SELECT COUNT(*) FROM DBARK_PROBE.MIGRATION_JOBS)=1
        AND (SELECT COUNT(*) FROM DBARK_PROBE.CHUNK_RECEIPTS)=4`)

	t.Run("rollback_on_changed_source", func(t *testing.T) {
		password := "Db8" + rand.Text()
		dest.Admin(t, `CREATE USER DBARK_ROLLBACK IDENTIFIED BY "`+password+`";
GRANT CREATE SESSION, CREATE TABLE TO DBARK_ROLLBACK;
GRANT SELECT ON V$INSTANCE TO DBARK_ROLLBACK;
GRANT SELECT ON V$DM_INI TO DBARK_ROLLBACK;
GRANT SELECT ON V$SESSIONS TO DBARK_ROLLBACK;`)
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid fixture endpoint")
		}
		u.User = url.UserPassword("DBARK_ROLLBACK", password)
		other := *m
		other.dir = t.TempDir()
		other.yaml = strings.Replace(strings.Replace(tuned, "DBARK_PROBE", "DBARK_ROLLBACK", 1), "workers: 3", "workers: 1", 1)
		other.env = []string{m.env[0], "DST8=" + u.String()}
		other.approve(t)
		other.capture(t, "capture.json", 0)
		// At batch_rows=1 the first row has already been inserted when
		// the second row changes the digest of the first two-row chunk.
		other.db.SQL(t, `USE dbark8
UPDATE dbo.[order"line]]s] SET tag=N'mutated' WHERE [a]]b]=-3`)
		other.cli(t, 7, other.applyArgs("paused")...)
		var paused load.Run
		if artifact.Decode([]byte(readFile(t, other.file("paused/run.json"))), &paused) != nil ||
			paused.Status != "PAUSED" || paused.ReadyForCutover || paused.LoadedRows != 0 {
			t.Fatal("reported success after source drift")
		}
		dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_ROLLBACK."order""line]s")=0
            AND NOT EXISTS (SELECT 1 FROM DBARK_ROLLBACK.CHUNK_RECEIPTS C JOIN DBA_OBJECTS O
                ON C.PHYSICAL_ID=O.OBJECT_ID WHERE O.OWNER='DBARK_ROLLBACK' AND O.OBJECT_NAME='order"line]s')
            AND NOT EXISTS (SELECT 1 FROM DBARK_ROLLBACK.MIGRATION_JOBS WHERE JOB_STATE='DATA_LOADED')`)
	})
}
