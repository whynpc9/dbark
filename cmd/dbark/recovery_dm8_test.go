//go:build dm8

package main_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

type recoveryCase struct {
	*migration
	db8               testkit.DM8
	user, chunk, addr string
	sealed            capture.Manifest
}

func dmIsolated(t *testing.T, db testkit.DM8, source *migration, name string) (*migration, string) {
	t.Helper()
	password := "Db8" + rand.Text()
	db.Admin(t, `CREATE USER `+name+` IDENTIFIED BY "`+password+`";
GRANT CREATE SESSION, CREATE TABLE TO `+name+`;
GRANT SELECT ON V$INSTANCE TO `+name+`;
GRANT SELECT ON V$DM_INI TO `+name+`;
GRANT SELECT ON V$SESSIONS TO `+name+`;`)
	u, err := url.Parse(strings.TrimPrefix(source.env[1], "DST8="))
	if err != nil {
		t.Fatal("invalid test gateway")
	}
	u.User = url.UserPassword(name, password)
	m := *source
	m.dir = t.TempDir()
	m.yaml = strings.ReplaceAll(m.yaml, "DBARK_PROBE", name)
	m.yaml = strings.Replace(m.yaml, "workers: 2, batch_rows: 2", "workers: 1, batch_rows: 1", 1)
	m.env = []string{m.env[0], "DST8=" + u.String()}
	if m.db.Kind == "postgresql" {
		m.yaml, _, _ = strings.Cut(m.yaml, "policy: {")
		m.crossApprove(t, m.crossInspect(t))
	} else {
		m.approve(t)
	}
	return &m, u.Host
}

func isolated(t *testing.T, db testkit.DM8, source *migration, name string) recoveryCase {
	t.Helper()
	m, addr := dmIsolated(t, db, source, name)
	sealed := m.capture(t, "capture.json", 0)
	for _, table := range sealed.Tables {
		if table.Rows == 5 && len(table.Chunks) == 3 && table.Chunks[1].Rows == 2 {
			return recoveryCase{m, db, name, table.Chunks[1].ID, addr, sealed}
		}
	}
	t.Fatal("missing middle chunk")
	return recoveryCase{}
}

func (c recoveryCase) sql(predicate string) string {
	return strings.ReplaceAll(predicate, "SCHEMA10", c.user)
}

func (c recoveryCase) visible(t *testing.T, committed bool) {
	t.Helper()
	want, rows := 0, 2
	if committed {
		want, rows = 1, 4
	}
	c.db8.AssertSQL(t, c.sql(fmt.Sprintf(`(SELECT COUNT(*) FROM SCHEMA10."order""line]s")=%d
		AND (SELECT COUNT(*) FROM SCHEMA10.CHUNK_RECEIPTS WHERE CHUNK_ID='%s')=%d
		AND NOT EXISTS (SELECT 1 FROM SCHEMA10.CHUNK_RECEIPTS WHERE COMPLETED<>1)`, rows, c.chunk, want)))
}

func (c recoveryCase) process() interruptedChunk {
	return interruptedChunk{c.migration, c.chunk, c.visible, func(t *testing.T) {
		c.db8.WaitSQL(t, c.sql(`EXISTS (SELECT 1 FROM V$TRXWAIT W
			JOIN V$SESSIONS H ON W.WAIT_FOR_ID=H.TRX_ID JOIN V$SESSIONS S ON W.ID=S.TRX_ID
			WHERE H.USER_NAME='SCHEMA10' AND S.USER_NAME='SCHEMA10' AND S.SESS_ID<>H.SESS_ID)
			AND NOT EXISTS (SELECT 1 FROM SCHEMA10.CHUNK_RECEIPTS WHERE CHUNK_ID='`+c.chunk+`')
			AND (SELECT COUNT(*) FROM SCHEMA10."order""line]s")=2`), 8*time.Second)
	}}
}
func (c recoveryCase) pauseChunk(t *testing.T, ctx context.Context, instrumented testkit.Binary, point string, proxy *faultproxy.Proxy) pausedChunk {
	return c.process().pauseChunk(t, ctx, instrumented, point, proxy)
}
func (c recoveryCase) disrupt(t *testing.T, instrumented testkit.Binary, point, action string, proxy *faultproxy.Proxy) load.Run {
	return c.process().disrupt(t, instrumented, point, action, proxy)
}
func (c recoveryCase) resume(t *testing.T, proxy *faultproxy.Proxy, interrupt bool) {
	c.process().resume(t, proxy, interrupt)
}

func (c recoveryCase) check(t *testing.T, before load.Run) {
	t.Helper()
	r, err := load.Read(c.file("run"))
	if err != nil || r.Identity != before.Identity || !slices.Equal(r.Tables, before.Tables) ||
		r.AttemptID == before.AttemptID || r.Status != "DATA_LOADED" || r.ReadyForCutover ||
		r.CompletedChunks != 4 || r.LoadedRows != 5 || len(r.UnknownChunks) != 0 {
		t.Fatal("wrong identity, attempt, or reconstructed progress")
	}
	s := c.status(t)
	if s.RunID != r.RunID || s.Status != "DATA_LOADED" || s.Target.LoadedRows != 5 ||
		s.Target.CompletedChunks != 4 || len(s.Differences) != 0 || s.CacheState != "present" {
		t.Fatal("cache and ledger did not converge", s)
	}
	// Check every original primary key and its payload with disql, as
	// well as the exact set of four physical receipt descriptors.
	predicate := `(SELECT COUNT(*) FROM SCHEMA10."order""line]s")=5
		AND (SELECT COUNT(*) FROM SCHEMA10."empty8")=0
		AND (SELECT COUNT(*) FROM SCHEMA10."order""line]s" WHERE
			("a]b"=-9223372036854775808 AND "note"='NEVER_LOG' AND LENGTHB("tag")=12)
			OR ("a]b"=-3 AND "tag"='' AND "amount"=1.00000001)
			OR ("a]b"=0 AND "tag" IS NULL AND "n"=2147483647)
			OR ("a]b"=9007199254740993 AND "tag"='four')
			OR ("a]b"=9223372036854775807 AND "amount"=19.99))=5
		AND (SELECT COUNT(*) FROM SCHEMA10.MIGRATION_JOBS WHERE OWNER_RUN_ID='` + r.RunID + `' AND JOB_STATE='DATA_LOADED')=1
		AND (SELECT COUNT(*) FROM SCHEMA10.CHUNK_RECEIPTS)=4
		AND (SELECT COUNT(*) FROM SCHEMA10.TABLE_RECEIPTS)=2`
	for i, table := range c.sealed.Tables {
		for _, chunk := range table.Chunks {
			w, err := r.Work(c.plan.Objects[i], r.Tables[i], chunk)
			if err != nil {
				t.Fatal(err)
			}
			predicate += fmt.Sprintf(` AND (SELECT COUNT(*) FROM SCHEMA10.CHUNK_RECEIPTS WHERE RUN_ID='%s'
					AND CHUNK_ID='%s' AND DESCRIPTOR_HASH='%s' AND ROW_QTY=%d AND DATA_DIGEST='%s'
					AND COMPLETED=1 AND CLAIM_SID=FINAL_SID AND CLAIM_XID=FINAL_XID)=1`,
				r.RunID, chunk.ID, w.Key.Descriptor, chunk.Rows, chunk.Digest)
		}
	}
	c.db8.AssertSQL(t, c.sql(predicate))
}

func TestResumeSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-recovery")
	}
	db := testkit.StartDM8(t)
	dsn, ca := db.Gateway(t)
	bin := testkit.BuildTagged(t, "dbark", "dm8")
	instrumented := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	source := prepare(t, bin, dsn, ca)
	dmRecovery(t, db, source, instrumented)
}

func dmRecovery(t *testing.T, db testkit.DM8, source *migration, instrumented testkit.Binary) {
	t.Helper()
	for i, tc := range []struct{ name, point, action string }{
		{"R-T01", "before_claim", "kill"},
		{"R-T02", "after_claim", "kill"},
		{"R-T03", "first_row", "cancel"},
		{"R-T04", "before_receipt", "disconnect"},
		{"R-T05", "before_commit", "disconnect"},
		{"R-T06", "before_commit", "drop"},
		{"R-T07", "before_commit", "delay"},
		{"R-T12/missing", "after_claim", "kill"},
		{"R-T12/corrupt", "before_commit", "drop"},
		{"R-T12/ahead", "before_receipt", "disconnect"},
		{"identity_and_ledger", "before_claim", "kill"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := isolated(t, db, source, fmt.Sprintf("DBARK_R%02d", i+1))
			proxy, err := faultproxy.Start(t.Context(), c.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			before := c.disrupt(t, instrumented, tc.point, tc.action, proxy)
			if err := os.Rename(c.file("approved"), c.file("plan")); err != nil {
				t.Fatal(err)
			}
			switch {
			case strings.HasPrefix(tc.name, "R-T12/"):
				c.damageCache(t, strings.TrimPrefix(tc.name, "R-T12/"), before)
			case tc.name == "identity_and_ledger":
				c.rejectDrift(t, before)
			case tc.action == "drop" || tc.action == "delay":
				s := c.status(t)
				if s.Cache == nil || s.Cache.Status != "RECOVERY_REQUIRED" ||
					!slices.Equal(s.Cache.UnknownChunks, []string{c.chunk}) || !slices.Contains(s.Differences, "unknown_chunks") ||
					(s.Target.LoadedRows == 4) != (tc.action == "drop") {
					t.Fatal("status lost the difference between an unknown outcome and a committed receipt")
				}
			}
			// Execution tuning is independent of sealed chunk boundaries.
			writeFile(t, c.file("migration.yaml"), []byte(strings.Replace(c.yaml, "workers: 1, batch_rows: 1", "workers: 3, batch_rows: 2", 1)))
			if tc.action == "delay" {
				c.resume(t, proxy, true)
				c.resume(t, proxy, false)
			} else {
				c.resume(t, nil, false)
			}
			c.check(t, before)
			if tc.name == "R-T12/missing" {
				// A lost local publication after the job commit requires
				// reconstruction only, followed by independent verification.
				prior, err := load.Read(c.file("run"))
				if err != nil || os.Remove(c.file("run/run.json")) != nil {
					t.Fatal("cannot remove cache")
				}
				c.resume(t, nil, false)
				c.check(t, prior)
				c.cli(t, 0, "verify", "--run-dir", "run")
				c.cli(t, 7, "resume", "--run-dir", "run")
				c.db8.AssertSQL(t, c.sql(`EXISTS (SELECT 1 FROM SCHEMA10.MIGRATION_JOBS WHERE JOB_STATE='READY_FOR_CUTOVER')`))
			}
		})
	}
}

func (c recoveryCase) rejectDrift(t *testing.T, before load.Run) {
	t.Helper()
	block := func(t *testing.T, code int) {
		t.Helper()
		original := readFile(t, c.file("run/run.json"))
		c.cli(t, code, "resume", "--run-dir", "run")
		if readFile(t, c.file("run/run.json")) != original {
			t.Fatal("rejected resume rewrote the checkpoint")
		}
		// One case deliberately marks a prior receipt incomplete.
		c.db8.AssertSQL(t, c.sql(`(SELECT COUNT(*) FROM SCHEMA10."order""line]s")=2
			AND NOT EXISTS (SELECT 1 FROM SCHEMA10.CHUNK_RECEIPTS WHERE CHUNK_ID='`+c.chunk+`')`))
	}
	// Evidence revocation, epoch changes and source database mismatches
	// permanently block their run. Test each with a separate paused run
	// in TestEvidenceSQLServerDM8/startup.
	for _, tc := range []struct {
		name, path, old, new string
		code                 int
	}{
		{"protocol", "run/recovery.json", `"run_version": 1`, `"run_version": 2`, 7},
		{"encoding", "run/run.json", before.Encoding, "other_encoding", 7},
		{"plan_approval", "plan/plan.json", before.PlanHash, strings.Repeat("0", 64), 7},
		{"capture_approval", "capture.json", before.CaptureHash, strings.Repeat("0", 64), 7},
		{"external_ddl", "plan/ddl.sql", "CREATE TABLE", "CREATE  TABLE", 7},
		{"target_namespace", "migration.yaml", c.user, "DBARK_PROBE", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := c.file(tc.path)
			old := readFile(t, path)
			defer writeFile(t, path, []byte(old))
			if !strings.Contains(old, tc.old) {
				t.Fatal("fixture value missing")
			}
			writeFile(t, path, []byte(strings.Replace(old, tc.old, tc.new, 1)))
			block(t, tc.code)
		})
	}
	t.Run("binding_missing", func(t *testing.T) {
		path := c.file("run/recovery.json")
		old := readFile(t, path)
		defer writeFile(t, path, []byte(old))
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		block(t, 7)
	})
	t.Run("wrong_key", func(t *testing.T) {
		t.Setenv("KEY8", "invalid")
		block(t, 7)
	})
	t.Run("copied_checkpoint", func(t *testing.T) {
		path := c.file("run/run.json")
		old := readFile(t, path)
		defer writeFile(t, path, []byte(old))
		foreign := before
		foreign.RunID = rand.Text()
		foreign.IdentityHash, _ = artifact.Hash(foreign.Identity)
		if err := artifact.ReplaceJSON(path, foreign); err != nil {
			t.Fatal(err)
		}
		if s := c.status(t); s.CacheState != "identity_mismatch" {
			t.Fatal("foreign run undetected")
		}
		block(t, 7)
	})
	for _, tc := range []struct{ name, table, field, changed, restore string }{
		{"owner", "MIGRATION_JOBS", "OWNER_RUN_ID", "foreign", before.RunID},
		{"job_approval", "MIGRATION_JOBS", "CAPTURE_HASH", "bad", before.CaptureHash},
		{"target_identity", "MIGRATION_JOBS", "TARGET_IDENTITY", "bad", before.TargetIdentity},
		{"generation", "TABLE_GENERATIONS", "GENERATION_NO", "2", "1"},
		{"ddl_step", "DDL_STEPS", "STEP_STATE", "INTENT", "EXPECTED"},
		{"receipt", "CHUNK_RECEIPTS", "COMPLETED", "0", "1"},
		{"receipt_owner", "CHUNK_RECEIPTS", "RUN_ID", "foreign", before.RunID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := func(v string) {
				c.db8.Admin(t, c.sql("UPDATE SCHEMA10."+tc.table+" SET "+tc.field+"='"+v+"';\nCOMMIT;"))
			}
			set(tc.changed)
			defer set(tc.restore)
			block(t, 7)
		})
	}
	t.Run("altered_controls", func(t *testing.T) {
		c.db8.Admin(t, c.sql("ALTER TABLE SCHEMA10.CHUNK_RECEIPTS ADD EXTRA INT;"))
		defer c.db8.Admin(t, c.sql("ALTER TABLE SCHEMA10.CHUNK_RECEIPTS DROP COLUMN EXTRA;"))
		block(t, 7)
	})
	t.Run("altered_table", func(t *testing.T) {
		c.db8.Admin(t, c.sql(`ALTER TABLE SCHEMA10."empty8" ADD EXTRA INT;`))
		defer c.db8.Admin(t, c.sql(`ALTER TABLE SCHEMA10."empty8" DROP COLUMN EXTRA;`))
		block(t, 7)
	})
}

func TestDM8ReleaseExcludesFaults(t *testing.T) {
	bin := testkit.BuildTagged(t, "dbark", "dm8")
	data, err := os.ReadFile(string(bin))
	if err != nil {
		t.Fatal(err)
	}
	for _, literal := range []string{"DBARK_TEST_POINT", "DBARK_TEST_PROXY", "DBARK_TEST_CHUNK", "DBARK_PAUSED", "before_discovery", "dm_before_table_receipt", "dm_before_table_commit", "wait_after_heap_block", "capture_short_cursor", "transfer_omit_tail", "transfer_abnormal_eof"} {
		if bytes.Contains(data, []byte(literal)) {
			t.Fatal("test-only injection present in release", literal)
		}
	}
}
