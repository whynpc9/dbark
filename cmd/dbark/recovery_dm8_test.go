//go:build dm8

package main_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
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

func isolated(t *testing.T, db testkit.DM8, source *migration, name string) recoveryCase {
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
	m.approve(t)
	sealed := m.capture(t, "capture.json", 0)
	for _, table := range sealed.Tables {
		if table.Rows == 5 && len(table.Chunks) == 3 && table.Chunks[1].Rows == 2 {
			return recoveryCase{&m, db, name, table.Chunks[1].ID, u.Host, sealed}
		}
	}
	t.Fatal("missing middle chunk")
	return recoveryCase{}
}

func (c recoveryCase) status(t *testing.T) load.Status {
	t.Helper()
	// Live status needs neither the source nor the capture encryption key.
	out := c.bin.RunIn(t, c.dir, []string{c.env[1], "SRC8=", "KEY8="}, "status", "--run-dir", "run", "--format", "json")
	c.safe(t, out.Stdout+out.Stderr)
	var s load.Status
	if out.Code != 0 || artifact.Decode([]byte(out.Stdout), &s) != nil || s.ReadyForCutover {
		t.Fatalf("unexpected status result %+v", out)
	}
	return s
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

type pausedChunk struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	scan   *bufio.Scanner
	out    *bytes.Buffer
	before load.Run
}

func (c recoveryCase) pauseChunk(t *testing.T, ctx context.Context, instrumented testkit.Binary, point string, proxy *faultproxy.Proxy) pausedChunk {
	t.Helper()
	cmd := exec.CommandContext(ctx, string(instrumented), c.applyArgs("run")...)
	cmd.Dir = c.dir
	cmd.Env = append(append(os.Environ(), c.env...), "DBARK_TEST_POINT="+point,
		"DBARK_TEST_CHUNK="+c.chunk, "DBARK_TEST_PROXY="+proxy.Address())
	var out bytes.Buffer
	cmd.Stdout = &out
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	logs, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	scan := bufio.NewScanner(logs)
	hit := false
	for scan.Scan() {
		c.safe(t, scan.Text())
		if scan.Text() == "DBARK_PAUSED "+point {
			hit = true
			break
		}
	}
	if !hit {
		t.Fatal("fault point not reached", point)
	}
	before, err := load.Read(c.file("run"))
	if err != nil || before.Status != "LOADING" {
		t.Fatal("no resumable run before interruption")
	}
	return pausedChunk{cmd, stdin, scan, &out, before}
}

// The child pauses only at the requested point of the second, two-row
// chunk. The parent kills the process, cancels it, or disrupts the actual
// worker socket. No fake DB or driver outcome is used.
func (c recoveryCase) disrupt(t *testing.T, instrumented testkit.Binary, point, action string, proxy *faultproxy.Proxy) load.Run {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	p := c.pauseChunk(t, ctx, instrumented, point, proxy)
	cmd, stdin, scan, out, before := p.cmd, p.stdin, p.scan, p.out, p.before
	var err error
	direct := c.chunk == "direct_second"
	if direct {
		if len(before.Tables) != 1 {
			t.Fatal("expected one direct table")
		}
		c.chunk = before.Tables[0].BatchID(1)
	}
	if s := c.status(t); s.RunID != before.RunID || s.Target.LoadedRows != 2 || s.Status != "LOADING" {
		t.Fatal("status must see only committed work during an active load")
	}
	var held <-chan struct{}
	switch action {
	case "compete":
		c.cli(t, 3, "resume", "--run-dir", "run", "--plan", "approved/plan.json")
		c.cli(t, 3, c.applyArgs("other")...)
		if current, err := load.Read(c.file("run")); err != nil || current.AttemptID != before.AttemptID {
			t.Fatal("competing controller replaced the cache")
		}
		action = "kill"
		err = cmd.Process.Kill()
	case "control_loss":
		// The child closes just the control connection, then waits for
		// cancellation of the in-flight source/target transfer.
	case "kill":
		err = cmd.Process.Kill()
	case "cancel":
		err = cmd.Process.Signal(os.Interrupt)
	case "disconnect":
		proxy.Close()
	case "drop":
		err = proxy.Arm()
	case "delay":
		held, err = proxy.Delay()
	default:
		t.Fatal("unknown action")
	}
	if err != nil {
		t.Fatal(err)
	}
	if action != "kill" {
		if _, err := stdin.Write([]byte("g")); err != nil {
			t.Fatal(err)
		}
	}
	stdin.Close()
	for scan.Scan() {
		c.safe(t, scan.Text())
	}
	err = cmd.Wait()
	c.safe(t, out.String())
	if ctx.Err() != nil || err == nil {
		t.Fatal("interrupted migration unexpectedly succeeded or timed out")
	}
	code := cmd.ProcessState.ExitCode()
	switch {
	case action == "kill":
		if cmd.ProcessState.Exited() {
			t.Fatal("process did not die by signal")
		}
	case action == "cancel":
		if code != 130 {
			t.Fatalf("cancellation exit %d", code)
		}
	case point == "before_receipt":
		if code != 5 && code != 4 {
			t.Fatalf("disconnect before receipt exit %d", code)
		}
	case code != 5:
		t.Fatalf("ambiguous COMMIT exit %d, want 5", code)
	}
	if code == 5 {
		var result struct {
			Status  string
			Outcome string   `json:"chunk_outcome"`
			Chunks  []string `json:"unknown_chunks"`
		}
		if json.Unmarshal(out.Bytes(), &result) != nil || result.Status != "RECOVERY_REQUIRED" ||
			action != "control_loss" && (result.Outcome != "UNKNOWN" || !slices.Equal(result.Chunks, []string{c.chunk})) {
			t.Fatal("missing UNKNOWN outcome", out.String())
		}
	}
	if held != nil {
		select {
		case <-held:
		case <-ctx.Done():
			t.Fatal("COMMIT request never reached the proxy")
		}
	}
	if action == "drop" && !proxy.Dropped() {
		t.Fatal("did not drop a real server reply")
	}
	if !direct {
		c.visible(t, action == "drop")
	}
	return before
}

func (c recoveryCase) resume(t *testing.T, proxy *faultproxy.Proxy, interrupt bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, string(c.bin), "resume", "--run-dir", "run")
	cmd.Dir, cmd.Env = c.dir, append(os.Environ(), c.env...)
	var out, log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	if proxy != nil {
		// Both transactions must still be alive, the second blocked on
		// the first, with neither a receipt nor its data visible.
		c.db8.WaitSQL(t, c.sql(`EXISTS (SELECT 1 FROM V$TRXWAIT W
			JOIN V$SESSIONS H ON W.WAIT_FOR_ID=H.TRX_ID JOIN V$SESSIONS S ON W.ID=S.TRX_ID
			WHERE H.USER_NAME='SCHEMA10' AND S.USER_NAME='SCHEMA10' AND S.SESS_ID<>H.SESS_ID)
			AND NOT EXISTS (SELECT 1 FROM SCHEMA10.CHUNK_RECEIPTS WHERE CHUNK_ID='`+c.chunk+`')
			AND (SELECT COUNT(*) FROM SCHEMA10."order""line]s")=2`), 8*time.Second)
		if s := c.status(t); s.Cache == nil || !slices.Equal(s.Cache.UnknownChunks, []string{c.chunk}) {
			t.Fatal("unresolved commit disappeared during reconciliation")
		}
		if interrupt {
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 130 {
				t.Fatal("cancelled claim decided the old outcome")
			}
			c.safe(t, out.String()+log.String())
			if s := c.status(t); s.Cache == nil || s.Cache.Status != "RECOVERY_REQUIRED" ||
				!slices.Equal(s.Cache.UnknownChunks, []string{c.chunk}) {
				t.Fatal("cancelled reconciliation lost UNKNOWN")
			}
			c.visible(t, false)
			return
		}
		if err := proxy.Release(); err != nil {
			t.Fatal(err)
		}
	}
	err := cmd.Wait()
	c.safe(t, out.String()+log.String())
	if err != nil || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), "DATA_LOADED") {
		t.Fatalf("resume failed %v %s %s", err, log.String(), out.String())
	}
	if proxy != nil && !proxy.Dropped() {
		t.Fatal("no server reply to the old COMMIT")
	}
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

func (c recoveryCase) damageCache(t *testing.T, kind string, before load.Run) {
	t.Helper()
	path := c.file("run/run.json")
	switch kind {
	case "missing":
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	case "corrupt":
		writeFile(t, path, []byte(`{"status":"READY_FOR_CUTOVER",`))
	case "ahead":
		before.Status, before.ReadyForCutover = "READY_FOR_CUTOVER", true
		before.CompletedChunks, before.LoadedRows = 4, 5
		if err := artifact.ReplaceJSON(path, before); err != nil {
			t.Fatal(err)
		}
	}
	s := c.status(t)
	if s.Status != "LOADING" || s.Target.LoadedRows >= 5 || s.Target.CompletedChunks >= 4 {
		t.Fatal("local cache overrode target progress")
	}
	if kind == "ahead" {
		if s.Cache == nil || s.Cache.Status != "READY_FOR_CUTOVER" ||
			!slices.Equal(s.Differences, []string{"status", "completed_chunks", "loaded_rows"}) {
			t.Fatal("missing cache differences", s)
		}
	} else if s.CacheState != kind || s.Cache != nil || !slices.Equal(s.Differences, []string{"cache_" + kind}) {
		t.Fatal("wrong cache diagnosis", s)
	}
	if kind == "missing" {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("status wrote a local checkpoint")
		}
	} else if kind == "corrupt" && readFile(t, path) != `{"status":"READY_FOR_CUTOVER",` {
		t.Fatal("status changed corrupted cache")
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
	for _, tc := range []struct {
		name, path, old, new string
		code                 int
	}{
		{"protocol", "run/recovery.json", `"run_version": 1`, `"run_version": 2`, 7},
		{"encoding", "run/run.json", before.Encoding, "other_encoding", 7},
		{"plan_approval", "plan/plan.json", before.PlanHash, strings.Repeat("0", 64), 7},
		{"capture_approval", "capture.json", before.CaptureHash, strings.Repeat("0", 64), 7},
		{"external_ddl", "plan/ddl.sql", "CREATE TABLE", "CREATE  TABLE", 7},
		{"epoch", "freeze.json", "freeze 8", "another freeze", 7},
		{"withdrawn_freeze", "freeze.json", `"writes_stopped":true`, `"writes_stopped":false`, 3},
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
	t.Run("source_database", func(t *testing.T) {
		bad := *c.migration
		bad.env = []string{strings.Replace(c.env[0], "database=dbark8", "database=master", 1), c.env[1]}
		bad.cli(t, 7, "resume", "--run-dir", "run")
		c.visible(t, false)
	})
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
	for _, literal := range []string{"DBARK_TEST_POINT", "DBARK_TEST_PROXY", "DBARK_TEST_CHUNK", "DBARK_PAUSED"} {
		if bytes.Contains(data, []byte(literal)) {
			t.Fatal("test-only injection present in release", literal)
		}
	}
}
