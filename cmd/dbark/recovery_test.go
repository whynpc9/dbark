//go:build dm8 || kingbasees || oceanbase

package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Share process and socket fault injection only. Each route supplies its
// own native checks of committed visibility and conflicting transactions.
type interruptedChunk struct {
	*migration
	chunk   string
	visible func(*testing.T, bool)
	wait    func(*testing.T)
}

func (c migration) status(t *testing.T) load.Status {
	t.Helper()
	s := c.liveStatus(t)
	if s.ReadyForCutover {
		t.Fatal("unexpected ready status")
	}
	return s
}

func (c migration) liveStatus(t *testing.T) load.Status {
	t.Helper()
	// Live status needs neither the source nor the capture encryption key.
	out := c.bin.RunIn(t, c.dir, []string{c.env[1], "SRC8=", "KEY8="}, "status", "--run-dir", "run", "--format", "json")
	c.safe(t, out.Stdout+out.Stderr)
	var s load.Status
	if out.Code != 0 || artifact.Decode([]byte(out.Stdout), &s) != nil {
		t.Fatalf("unexpected status result %+v", out)
	}
	return s
}

func (c migration) damageCache(t *testing.T, kind string, before load.Run) {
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

type pausedChunk struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	scan   *bufio.Scanner
	out    *bytes.Buffer
	before load.Run
}

func (c interruptedChunk) pauseChunk(t *testing.T, ctx context.Context, instrumented testkit.Binary, point string, proxy *faultproxy.Proxy) pausedChunk {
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
func (c interruptedChunk) disrupt(t *testing.T, instrumented testkit.Binary, point, action string, proxy *faultproxy.Proxy) load.Run {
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

func (c interruptedChunk) resume(t *testing.T, proxy *faultproxy.Proxy, interrupt bool) {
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
		c.wait(t)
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

func (p pausedChunk) proceed(t *testing.T, m *migration, code int) {
	t.Helper()
	if _, err := p.stdin.Write([]byte("g")); err != nil {
		t.Fatal(err)
	}
	p.stdin.Close()
	for p.scan.Scan() {
		m.safe(t, p.scan.Text())
	}
	if err := p.scan.Err(); err != nil {
		t.Fatal(err)
	}
	_ = p.cmd.Wait()
	m.safe(t, p.out.String())
	if got := p.cmd.ProcessState.ExitCode(); got != code {
		t.Fatalf("interrupted writer exit %d, want %d", got, code)
	}
}

// Each route uses its own native waiter and committed-data assertions.
func exerciseChunkRecovery(t *testing.T, address string, fault testkit.Binary, fixture func(*testing.T, int) interruptedChunk, confirm func(*testing.T, *migration)) {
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixture(t, i)
			m := c.migration
			proxy, err := faultproxy.Start(t.Context(), address)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			before := c.disrupt(t, fault, tc.point, tc.action, proxy)
			m.planForResume(t)
			if damage, ok := strings.CutPrefix(tc.name, "R-T12/"); ok {
				m.damageCache(t, damage, before)
			}
			if tc.action == "delay" {
				// Cancelling the wait must leave the old commit UNKNOWN.
				c.resume(t, proxy, true)
				c.resume(t, proxy, false)
			} else {
				c.resume(t, nil, false)
			}
			r, err := load.Read(m.file("run"))
			if err != nil || r.Identity != before.Identity || !slices.Equal(r.Tables, before.Tables) || r.AttemptID == before.AttemptID ||
				r.Status != "DATA_LOADED" || r.ReadyForCutover || r.CompletedChunks != 4 || r.LoadedRows != 5 || len(r.UnknownChunks) != 0 {
				t.Fatal("resume failed to reconstruct original run")
			}
			confirm(t, m)
		})
	}
}
