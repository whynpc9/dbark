//go:build dm8

package main_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

// Only the test administrator can terminate this disposable instance's
// single dbark source session. The migrator never needs that permission.
func (c recoveryCase) disconnectSource(t *testing.T) {
	t.Helper()
	sid, err := strconv.Atoi(c.db.SQL(t, `SELECT session_id FROM sys.dm_exec_sessions WHERE
		database_id=DB_ID('dbark8') AND program_name='dbark' AND is_user_process=1`))
	if err != nil || sid <= 0 {
		t.Fatal("expected exactly one live source session")
	}
	c.db.SQL(t, fmt.Sprintf("KILL %d", sid))
}

func (c recoveryCase) interrupt(t *testing.T, p pausedChunk, force bool) {
	t.Helper()
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	// Synchronize on actual admission closure, not a sleep between signals.
	for p.scan.Scan() {
		c.safe(t, p.scan.Text())
		if strings.Contains(p.scan.Text(), "interrupt received") {
			if force {
				if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
					t.Fatal(err)
				}
			}
			return
		}
	}
	t.Fatal("missing interrupt acknowledgement")
}

func (c recoveryCase) finishChunk(t *testing.T, p pausedChunk, code int, release bool) string {
	t.Helper()
	if release {
		if _, err := p.stdin.Write([]byte("g")); err != nil {
			t.Fatal(err)
		}
		p.stdin.Close()
	}
	var log strings.Builder
	for p.scan.Scan() {
		c.safe(t, p.scan.Text())
		fmt.Fprintln(&log, p.scan.Text())
	}
	_ = p.cmd.Wait()
	c.safe(t, p.out.String())
	if p.cmd.ProcessState.ExitCode() != code || strings.Contains(log.String(), "%") {
		t.Fatalf("got %d want %d, logs %s output %s", p.cmd.ProcessState.ExitCode(), code, log.String(), p.out.String())
	}
	if os.Rename(c.file("approved"), c.file("plan")) != nil {
		t.Fatal("cannot stage the original plan")
	}
	return log.String()
}

func (c recoveryCase) verifyProgress(t *testing.T, audited bool) {
	t.Helper()
	out := c.bin.RunIn(t, c.dir, c.env, "verify", "--run-dir", "run")
	c.safe(t, out.Stdout+out.Stderr)
	if out.Code != 0 || !json.Valid([]byte(out.Stdout)) || !strings.Contains(out.Stderr, "read_rows=5 committed_rows=5 verified_rows=5") || strings.Contains(out.Stderr, "%") {
		t.Fatalf("invalid verification progress %+v", out)
	}
	var r verify.Report
	doc := readFile(t, c.file("run/verify.json"))
	c.safe(t, doc)
	if json.Unmarshal([]byte(doc), &r) != nil || !r.ReadyForCutover || r.EvidenceLevel != c.plan.Policy.Consistency ||
		slices.Contains(r.Pending, "source_unchanged_not_guaranteed_without_independent_audit") == audited {
		t.Fatal("verification overstates or omits the source guarantee")
	}
}

func (c *recoveryCase) captureAudited(t *testing.T) string {
	t.Helper()
	audit := c.attest(t, "frozen_writes")
	c.sealed = c.capture(t, "audited.json", 0)
	if err := os.Rename(c.file("audited.json"), c.file("capture.json")); err != nil {
		t.Fatal(err)
	}
	return audit
}

func TestEvidenceSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-evidence")
	}
	db := testkit.StartDM8(t)
	dsn, ca := db.Gateway(t)
	bin := testkit.BuildTagged(t, "dbark", "dm8")
	instrumented := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	source := prepare(t, bin, dsn, ca)
	for i, scenario := range []string{"grace", "force", "disconnect", "reconnect", "exhaust", "R-T18", "R-T19", "identity"} {
		t.Run(scenario, func(t *testing.T) {
			c := isolated(t, db, source, fmt.Sprintf("DBARK_E%02d", i+1))
			var audit string
			if scenario == "reconnect" || scenario == "exhaust" || scenario == "R-T18" || scenario == "R-T19" || scenario == "identity" {
				audit = c.captureAudited(t)
			}
			if scenario == "exhaust" {
				writeFile(t, c.file("migration.yaml"), []byte(strings.Replace(c.yaml, "limits: {", "limits: {retry_max_attempts: 1, ", 1)))
			}
			proxy, err := faultproxy.Start(t.Context(), c.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			point := "after_claim"
			if scenario == "force" {
				point = "before_commit"
			}
			p := c.pauseChunk(t, ctx, instrumented, point, proxy)
			switch scenario {
			case "grace", "force":
				force := scenario == "force"
				c.interrupt(t, p, force)
				log := c.finishChunk(t, p, 130, !force)
				if force {
					r, err := load.Read(c.file("run"))
					if err != nil || r.Status != "LOADING" || p.out.Len() != 0 {
						t.Fatal("forced exit invented a transaction result")
					}
				} else if !strings.Contains(log, "read_rows=4 committed_rows=4 verified_rows=0") || !strings.Contains(p.out.String(), "PAUSED") {
					t.Fatal("active chunk did not finish during grace", log, p.out.String())
				}
				c.visible(t, !force)
				c.resume(t, nil, false)
				c.check(t, p.before)
				c.verifyProgress(t, false)
			case "disconnect", "reconnect", "exhaust":
				c.disconnectSource(t)
				if scenario == "disconnect" {
					log := c.finishChunk(t, p, 3, true)
					if !strings.Contains(log, "new consistent source") || !strings.Contains(log, "completed verified package") || strings.Contains(log, "retry class") {
						t.Fatal("no safe recovery advice", log)
					}
					c.visible(t, false)
					c.cli(t, 3, "resume", "--run-dir", "run")
					c.visible(t, false)
				} else if scenario == "exhaust" {
					log := c.finishChunk(t, p, 4, true)
					if strings.Contains(log, "retry class") || !strings.Contains(p.out.String(), `"error_class":"connection"`) {
						t.Fatal("retry limit ignored", log, p.out.String())
					}
					c.visible(t, false)
					c.resume(t, nil, false)
					c.check(t, p.before)
				} else {
					log := c.finishChunk(t, p, 0, true)
					if strings.Count(log, "retry class=connection attempt=2") != 1 || !strings.Contains(log, "committed_rows=5 verified_rows=0") {
						t.Fatal("missing successful whole-chunk retry", log)
					}
					if s := c.status(t); s.Target.LoadedRows != 5 || s.Target.CompletedChunks != 4 {
						t.Fatal("duplicate or missing work after reconnect")
					}
					c.verifyProgress(t, true)
				}
			case "identity":
				// Only the disposable, otherwise idle SQL Server fixture
				// changes identity. The same DBA grant is still present.
				c.db.SQL(t, `ALTER DATABASE dbark8 SET NEW_BROKER WITH ROLLBACK IMMEDIATE`)
				c.finishChunk(t, p, 7, true)
				c.visible(t, false)
				// The recorded loss blocks resume before reopening the source.
				c.cli(t, 3, "resume", "--run-dir", "run")
				c.visible(t, false)
			case "R-T18", "R-T19":
				if scenario == "R-T18" {
					writeFile(t, c.file("freeze.json"), []byte(strings.Replace(c.proof, `"writes_stopped":true`, `"writes_stopped":false`, 1)))
				} else {
					// Edit one already committed source value. Neither the next
					// range's digest nor any of these weak indicators changes.
					weak := `SELECT COUNT_BIG(*),MAX([a]]b]) FROM dbark8.dbo.[order"line]]s]`
					before := c.db.SQL(t, weak)
					c.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET tag=N'changed' WHERE [a]]b]=-3`)
					defer c.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET tag=N'' WHERE [a]]b]=-3`)
					if before != c.db.SQL(t, weak) {
						t.Fatal("weak indicators changed")
					}
					writeFile(t, c.file("audit.json"), []byte(strings.Replace(audit, "unchanged", "changed", 1)))
				}
				c.finishChunk(t, p, 3, true)
				c.visible(t, false)
				writeFile(t, c.file("freeze.json"), []byte(c.proof))
				writeFile(t, c.file("audit.json"), []byte(audit))
				c.cli(t, 3, "resume", "--run-dir", "run")
				c.visible(t, false)
			}
		})
	}
	t.Run("startup", func(t *testing.T) {
		for i, why := range []string{"audit", "epoch", "withdrawn_freeze", "source_database", "verify", "schema", "verify_schema",
			"discovery", "verify_discovery", "audited_discovery", "connect", "verify_connect", "audited_connect",
			"handshake", "verify_handshake", "audited_handshake"} {
			t.Run(why, func(t *testing.T) {
				c := isolated(t, db, source, fmt.Sprintf("DBARK_START%02d", i+1))
				phase, audited := strings.CutPrefix(strings.TrimPrefix(why, "verify_"), "audited_")
				var audit string
				if why == "audit" || why == "verify" || audited {
					audit = c.captureAudited(t)
				}
				cmd := "resume"
				if why == "verify" || strings.HasPrefix(why, "verify_") {
					cmd = "verify"
					c.cli(t, 0, c.applyArgs("run")...)
					c.approveResume(t)
				} else {
					proxy, err := faultproxy.Start(t.Context(), c.addr)
					if err != nil {
						t.Fatal(err)
					}
					defer proxy.Close()
					ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
					defer cancel()
					p := c.pauseChunk(t, ctx, instrumented, "after_claim", proxy)
					c.interrupt(t, p, false)
					c.finishChunk(t, p, 130, true)
					c.visible(t, true)
				}
				cache := readFile(t, c.file("run/run.json"))
				before := c.status(t).Target
				bad := *c.migration
				code := 3
				switch why {
				case "audit", "verify":
					writeFile(t, c.file("audit.json"), []byte(strings.Replace(audit, "unchanged", "revoked", 1)))
				case "epoch":
					code = 7
					writeFile(t, c.file("freeze.json"), []byte(strings.Replace(c.proof, "freeze 8", "another freeze", 1)))
				case "withdrawn_freeze":
					writeFile(t, c.file("freeze.json"), []byte(strings.Replace(c.proof, `"writes_stopped":true`, `"writes_stopped":false`, 1)))
				case "source_database":
					code = 7
					bad.env = []string{strings.Replace(c.env[0], "database=dbark8", "database=master", 1), c.env[1]}
				}
				switch phase {
				case "schema":
					bad.rejectSchemaDrift(t, cmd, "--run-dir", "run")
				case "discovery", "connect", "handshake":
					bad.bin = instrumented
					bad.dropStartupResponse(t, phase, audited, cmd, "--run-dir", "run")
					if audited {
						if cache != readFile(t, c.file("run/run.json")) || !reflect.DeepEqual(before, c.status(t).Target) {
							t.Fatal("audited startup failure changed progress")
						}
						c.cli(t, 0, "resume", "--run-dir", "run")
						c.verifyProgress(t, true)
						return
					}
				default:
					bad.cli(t, code, cmd, "--run-dir", "run")
				}
				if _, err := os.Stat(c.file("run/source-interrupted")); err != nil {
					t.Fatal("missing durable interruption record", err)
				}
				writeFile(t, c.file("freeze.json"), []byte(c.proof))
				if audit != "" {
					writeFile(t, c.file("audit.json"), []byte(audit))
				}
				c.cli(t, 3, cmd, "--run-dir", "run")
				if cache != readFile(t, c.file("run/run.json")) || !reflect.DeepEqual(before, c.status(t).Target) {
					t.Fatal("startup rejection advanced the local cache or target")
				}
				if cmd != "verify" {
					c.visible(t, true)
				}
			})
		}
	})
	t.Run("decode", func(t *testing.T) {
		for _, phase := range []string{"apply", "verify"} {
			t.Run(phase, func(t *testing.T) {
				c := isolated(t, db, source, "DBARK_DECODE_"+strings.ToUpper(phase))
				c.captureAudited(t)
				retry := "resume"
				if phase == "verify" {
					c.cli(t, 0, c.applyArgs("run")...)
					c.approveResume(t)
					retry = "verify"
				}
				c.invalidFixedValue(t, false, func() {
					if phase == "apply" {
						c.cli(t, 3, c.applyArgs("run")...)
						c.approveResume(t)
						c.visible(t, false)
						return
					}
					c.cli(t, 6, "verify", "--run-dir", "run")
					var report verify.Report
					if json.Unmarshal([]byte(readFile(t, c.file("run/verify.json"))), &report) != nil ||
						report.Status != "BLOCKED" || report.ReadyForCutover || !slices.Contains(report.Unverified, "invalid_comparison_value") {
						t.Fatal("lost the failed comparison report")
					}
				})
				if _, err := os.Stat(c.file("run/source-interrupted")); err != nil {
					t.Fatal("missing durable interruption record", err)
				}
				before := c.status(t).Target
				c.cli(t, 3, retry, "--run-dir", "run")
				if !reflect.DeepEqual(before, c.status(t).Target) {
					t.Fatal("repaired source let the rejected run advance")
				}
			})
		}
	})
	t.Run("interrupted_comparison", func(t *testing.T) {
		c := isolated(t, db, source, "DBARK_COMPARE")
		// Keep a valid, wider value in the final range. The local byte
		// limit only fails once both earlier ranges have been compared.
		c.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET tag=REPLICATE(N'x',50) WHERE [a]]b]=9223372036854775807`)
		defer c.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET tag=N'five' WHERE [a]]b]=9223372036854775807`)
		c.captureAudited(t)
		c.cli(t, 0, c.applyArgs("run")...)
		c.approveResume(t)
		tight := strings.Replace(c.yaml, "limits: {", "limits: {max_value_bytes: 42, ", 1)
		writeFile(t, c.file("tight.yaml"), []byte(tight))
		verifyLimited := func() {
			t.Helper()
			out := c.bin.RunIn(t, c.dir, c.env, "verify", "--run-dir", "run", "--config", "tight.yaml")
			c.safe(t, out.Stdout+out.Stderr)
			if out.Code != 3 || !strings.Contains(out.Stderr, "check=value_bytes") {
				t.Fatal("expected a local limit in the final range", out)
			}
		}
		verifyLimited()
		c.verifyProgress(t, true)
		func() {
			c.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET tag=N'changed' WHERE [a]]b]=-3`)
			defer c.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET tag=N'' WHERE [a]]b]=-3`)
			verifyLimited()
		}()
		if _, err := os.Stat(c.file("run/source-interrupted")); err != nil {
			t.Fatal("later failure erased a first-range mismatch", err)
		}
		before := c.status(t).Target
		if c.cli(t, 3, "verify", "--run-dir", "run") != "" || !reflect.DeepEqual(before, c.status(t).Target) {
			t.Fatal("restoring the first range allowed verification to continue")
		}
	})
	t.Run("immutable_source", func(t *testing.T) {
		c := isolated(t, db, source, "DBARK_FIXED")
		c.dir = t.TempDir()
		c.approveMode(t, "immutable_source")
		c.attest(t, "immutable_source")
		c.db.SQL(t, `ALTER DATABASE dbark8 SET READ_ONLY WITH ROLLBACK IMMEDIATE`)
		c.capture(t, "capture.json", 0)
		c.cli(t, 0, c.applyArgs("run")...)
		if err := os.Rename(c.file("approved"), c.file("plan")); err != nil {
			t.Fatal(err)
		}
		c.verifyProgress(t, true)
	})
}

func TestEvidenceSQLServerDM8PriorRun(t *testing.T) {
	prev := os.Getenv("DBARK_V8_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_V8_ROOT to the pre-evidence v8 build")
	}
	checkPriorBinding(t, prev, 3)
}
