//go:build dm8

package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

const (
	grantPrograms   = "GRANT CREATE PROCEDURE TO DBARK_PROBE;"
	foreignFunction = `CREATE FUNCTION DBARK_PROBE."fn_net"(N INT) RETURN INT AS
BEGIN RETURN N+60; END;
/
`
	dropForeign = `DROP FUNCTION DBARK_PROBE."fn_net";`
)

func TestDeployProgramsSQLServerDM8(t *testing.T) {
	f := programSetup(t)
	t.Log("scripted agent, TTY coverage waiver, approval revocation and signed decision")
	f.prepareApprovals(t)
	f.loadData(t)
	args := f.deployment()
	f.operator(t, 3, args...) // DATA_LOADED is not enough.
	// Optionally have the previous writer issue both the public report
	// and its authenticated details. Never synthesize an older report.
	initial, version := *f.data, verify.FormatVersion
	if prev := os.Getenv("DBARK_VERIFY_V8_ROOT"); prev != "" {
		root, err := filepath.Abs(prev)
		if err != nil {
			t.Fatal(err)
		}
		initial.bin, version = testkit.Binary(filepath.Join(root, "bin/dbark")), 8
	}
	if r := initial.verify(t, 0); r.FormatVersion != version || r.Programmability != nil {
		t.Fatal("unexpected data-only verification report")
	}
	t.Logf("initial data-only verification v%d", version)
	t.Log("full data run, plan and signature preflight, grants and closed write window")
	f.checkAdmission(t)
	t.Log("kill at each transaction and DDL boundary, independently check physical identity")
	f.interruptEachStep(t)
	f.operator(t, 0, args...)
	f.assertPublished(t)
	f.checkDelivery(t)
	// A subsequent verify has no access to the program workspace or test
	// credentials. It must still account for both programs and all DDL.
	if err := os.Rename(f.data.file("prog"), f.data.file("removed")); err != nil {
		t.Fatal(err)
	}
	r := f.data.verify(t, 0)
	f.assertReport(t, r)
	f.data.cli(t, 0, "cleanup", "--dry-run", "--include-verify-details", "--run-dir", "run")
	if err := os.Rename(f.data.file("removed"), f.data.file("prog")); err != nil {
		t.Fatal(err)
	}
	f.operator(t, 0, args...) // Same proof, already EXPECTED, no DDL repeated.
	f.assertPublished(t)
	t.Log("standalone full verification and cleanup inventory passed, idempotent deployment retained both IDs")
	// Neither logical access nor a same-count update may go unnoticed.
	f.dm.Admin(t, `GRANT EXECUTE ON DBARK_PROBE."fn_net" TO DBARK_BUSINESS;`)
	f.operator(t, 3, args...)
	f.dm.Admin(t, `REVOKE EXECUTE ON DBARK_PROBE."fn_net" FROM DBARK_BUSINESS;`)
	f.pauseAt(t, "after_prog_install", func() {
		f.dm.Admin(t, `UPDATE DBARK_PROBE."Orders" SET "amount"=81 WHERE "id"=7;
COMMIT;`)
	}, 7)
	f.assertNotReady(t)
	f.expectState(t, netName, "deployed", "blocked")
	f.operator(t, 3, args...)
	t.Log("the changed row kept the run out of READY_FOR_CUTOVER")
}

func (f *programFixture) checkAdmission(t *testing.T) {
	t.Helper()
	args := f.deployment()
	wrong := slices.Clone(args)
	wrong[4] = strings.Repeat("0", 64)
	f.operator(t, 7, wrong...)
	f.operator(t, 7, args[:5]...) // Missing trust anchor for the signed caller.
	f.operator(t, 2, append(args, "--yes")...)
	writeFile(t, f.data.file("wrong.yaml"), []byte(strings.Replace(f.data.yaml, "namespace: DBARK_PROBE", "namespace: DBARK_OTHER", 1)))
	f.operator(t, 7, append(args, "--config", "wrong.yaml")...)
	restore := appendTo(t, f.data.file("prog/prog-plan.json"), " ")
	f.operator(t, 7, args...)
	restore()
	restore = appendTo(t, filepath.Join(f.a.Workspace(t, totalName), "results/approve.json"), " ")
	f.operator(t, 7, args...)
	restore()
	restore = appendTo(t, f.data.file("run/verify.json"), " ")
	f.operator(t, 3, args...)
	restore()
	f.dm.Admin(t, "UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='WRITES_OPEN'; COMMIT;")
	f.operator(t, 3, args...)
	f.dm.Admin(t, `UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='READY_FOR_CUTOVER';
COMMIT;
GRANT UPDATE ON DBARK_PROBE."Orders" TO DBARK_BUSINESS;`)
	f.operator(t, 3, args...)
	f.dm.Admin(t, `REVOKE UPDATE ON DBARK_PROBE."Orders" FROM DBARK_BUSINESS;
GRANT SELECT ON DBARK_PROBE."Orders" TO DBARK_BUSINESS;`)
	f.operator(t, 3, args...)
	f.dm.Admin(t, `REVOKE SELECT ON DBARK_PROBE."Orders" FROM DBARK_BUSINESS;`)
	if out := f.operator(t, 3, args...); !strings.Contains(out.Stderr, "permission") {
		t.Fatal("creation privilege not checked")
	}
	f.dm.Admin(t, grantPrograms+"\n"+foreignFunction)
	if out := f.operator(t, 7, args...); !strings.Contains(out.Stderr, "conflicting") {
		t.Fatal("unowned function accepted")
	}
	f.dm.AssertSQL(t, `DBARK_PROBE."fn_net"(3)=63`)
	f.dm.Admin(t, dropForeign)
	f.dm.AssertSQL(t, `(SELECT JOB_STATE FROM DBARK_PROBE.MIGRATION_JOBS)='READY_FOR_CUTOVER'
		AND NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='FUNCTION')`)
	if _, err := os.Lstat(f.data.file("run/programs.enc")); !os.IsNotExist(err) {
		t.Fatal("unauthorized deployment left evidence")
	}
}

func (f *programFixture) interruptEachStep(t *testing.T) {
	t.Helper()
	f.pauseAt(t, "before_prog_pending", nil, -1)
	// A normal verify must not consume the sole admission proof when
	// preparation was interrupted before the first transaction.
	f.data.cli(t, 3, "verify", "--run-dir", "run")
	f.dm.AssertSQL(t, `(SELECT JOB_STATE FROM DBARK_PROBE.MIGRATION_JOBS)='READY_FOR_CUTOVER'
		AND NOT EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS WHERE STEP_STATE='PENDING')`)
	f.pauseAt(t, "after_prog_pending", nil, -1)
	// The kill can precede publication of the local VERIFYING cache.
	// Online status must take its decision from the target job.
	var status load.Status
	if json.Unmarshal([]byte(f.data.cli(t, 0, "status", "--run-dir", "run")), &status) != nil || status.ReadyForCutover || status.Status != "VERIFYING" {
		t.Fatal("the old local verification overruled the live ledger")
	}
	f.data.cli(t, 3, "verify", "--run-dir", "run")
	f.dm.AssertSQL(t, `(SELECT JOB_STATE FROM DBARK_PROBE.MIGRATION_JOBS)='VERIFYING'
		AND (SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS WHERE STEP_STATE='PENDING')=2`)
	f.dm.Admin(t, `CREATE TABLE DBARK_BUSINESS.PROGRAM_IDS(NAME VARCHAR(128),INITIAL_ID BIGINT);`)
	first := f.plan.DAG[0]
	f.dm.Admin(t, `CREATE TABLE DBARK_BUSINESS.ORIGINAL_STEP AS SELECT EXPECTED_HASH FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+first+`';
UPDATE DBARK_PROBE.DDL_STEPS SET EXPECTED_HASH='`+strings.Repeat("0", 64)+`' WHERE STEP_ID='`+first+`';
COMMIT;`)
	f.operator(t, 7, f.deployment()...)
	f.assertNotReady(t)
	f.dm.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='FUNCTION')`)
	f.dm.Admin(t, `UPDATE DBARK_PROBE.DDL_STEPS SET EXPECTED_HASH=(SELECT EXPECTED_HASH FROM DBARK_BUSINESS.ORIGINAL_STEP) WHERE STEP_ID='`+first+`';
COMMIT;`)
	for i, u := range f.plan.Ordered() {
		id := u.StableID
		f.pauseAt(t, "before_prog_create_"+id, func() {
			if i == 0 {
				f.operator(t, 4, append(f.deployment(), "--wait", "0s")...)
			}
		}, -1)
		f.assertNotReady(t)
		f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+id+`' AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL)
			AND NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='`+u.Name+`')`)
		if i == 0 {
			// Even an intent does not entitle dbark to adopt somebody else's SQL.
			f.dm.Admin(t, foreignFunction)
			if out := f.operator(t, 7, f.deployment()...); !strings.Contains(out.Stderr, "conflicting") {
				t.Fatal("unowned intent accepted")
			}
			f.dm.AssertSQL(t, `DBARK_PROBE."fn_net"(3)=63`)
			f.dm.Admin(t, dropForeign+"\nREVOKE CREATE PROCEDURE FROM DBARK_PROBE;")
			if out := f.operator(t, 4, f.deployment()...); !strings.Contains(out.Stderr, "absent") {
				t.Fatal("missing DDL outcome")
			}
			f.dm.Admin(t, grantPrograms)
		}
		f.pauseAt(t, "after_prog_create_"+id, nil, -1)
		f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='`+u.Name+`' AND STATUS='VALID')
			AND EXISTS (SELECT 1 FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+id+`' AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL)`)
		f.dm.Admin(t, `INSERT INTO DBARK_BUSINESS.PROGRAM_IDS SELECT OBJECT_NAME,OBJECT_ID FROM DBA_OBJECTS
			WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='`+u.Name+`';
COMMIT;`)
		f.pauseAt(t, "after_prog_publish_"+id, nil, -1)
		f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS S JOIN DBARK_BUSINESS.PROGRAM_IDS P
			ON S.PHYSICAL_ID=P.INITIAL_ID WHERE S.STEP_ID='`+id+`' AND S.STEP_STATE='EXPECTED' AND P.NAME='`+u.Name+`')`)
	}
}

func (f *programFixture) assertNotReady(t *testing.T) {
	t.Helper()
	r, err := load.Read(f.data.file("run"))
	if err != nil || r.ReadyForCutover || r.Status != "VERIFYING" && r.Status != "BLOCKED" {
		t.Fatal("unsafe local cutover state")
	}
	var v verify.Report
	if artifact.Decode([]byte(readFile(t, f.data.file("run/verify.json"))), &v) != nil || v.ReadyForCutover || v.Programmability == nil {
		t.Fatal("unsafe report")
	}
	for _, o := range v.Programmability.Objects {
		if o.Final == deploy.Verified {
			t.Fatal("prematurely verified")
		}
	}
	f.dm.AssertSQL(t, `(SELECT JOB_STATE FROM DBARK_PROBE.MIGRATION_JOBS) IN ('VERIFYING','BLOCKED')`)
}

func (f *programFixture) assertPublished(t *testing.T) {
	t.Helper()
	var status load.Status
	if json.Unmarshal([]byte(f.data.cli(t, 0, "status", "--run-dir", "run")), &status) != nil ||
		!status.ReadyForCutover || status.Status != "READY_FOR_CUTOVER" || len(status.Differences) > 0 {
		t.Fatal("the deployment was not reflected in live run progress")
	}
	f.dm.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS S JOIN DBARK_PROBE.MIGRATION_JOBS J ON S.RUN_ID=J.OWNER_RUN_ID
		JOIN DBA_OBJECTS O ON O.OWNER='DBARK_PROBE' AND O.OBJECT_ID=S.PHYSICAL_ID
		JOIN DBARK_BUSINESS.PROGRAM_IDS P ON P.INITIAL_ID=O.OBJECT_ID AND P.NAME=O.OBJECT_NAME
		WHERE S.STEP_STATE='EXPECTED' AND J.JOB_STATE='READY_FOR_CUTOVER' AND O.OBJECT_TYPE='FUNCTION' AND O.STATUS='VALID')=2
		AND DBARK_PROBE."fn_net"(80,0.25)=60 AND DBARK_PROBE."fn_total"(7)=60 AND DBARK_PROBE."fn_total"(8)=0`)
	var r verify.Report
	if artifact.Decode([]byte(readFile(t, f.data.file("run/verify.json"))), &r) != nil {
		t.Fatal("malformed verify report")
	}
	f.assertReport(t, r)
}

func (f *programFixture) assertReport(t *testing.T, r verify.Report) {
	t.Helper()
	if r.FormatVersion != verify.FormatVersion || !r.ReadyForCutover || !r.ScopeComplete || r.Level != "full" || r.Coverage.Matched != 1 || r.Programmability == nil ||
		r.Programmability.PlanHash != f.plan.Hash || r.Programmability.Scope != deploy.VerificationScope {
		t.Fatal("missing program or independent data evidence")
	}
	got, _ := artifact.Hash(r.Programmability)
	want, _ := artifact.Hash(f.plan.Checklist(true))
	if got != want {
		t.Fatal("verified checklist differs from approved scope")
	}
}

// The fault binary pauses just around a real driver call. Kill means the
// OS kill operation, not an injected return code or a simulated receipt.
func (f *programFixture) pauseAt(t *testing.T, point string, at func(), want int) {
	t.Helper()
	f.pauseCommand(t, point, at, want, append([]string{"prog"}, f.deployment()...)...)
}

func (f *programFixture) pauseCommand(t *testing.T, point string, at func(), want int, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, string(f.fault), args...)
	cmd.Dir = f.dir
	cmd.Env = append(append(os.Environ(), f.env...), "DBARK_TEST_POINT="+point)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	log, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	scan := bufio.NewScanner(log)
	var lines []string
	hit := false
	for scan.Scan() {
		f.data.safe(t, scan.Text())
		if scan.Text() == "DBARK_PAUSED "+point {
			hit = true
			if at != nil {
				at()
			}
			if want < 0 {
				err = cmd.Process.Kill()
			} else {
				_, err = fmt.Fprintln(in, "g")
			}
			if err != nil {
				t.Fatal(err)
			}
		} else {
			lines = append(lines, scan.Text())
		}
	}
	_ = cmd.Wait()
	f.data.safe(t, stdout.String())
	if !hit || ctx.Err() != nil || cmd.ProcessState.ExitCode() != want {
		t.Fatalf("fault point %s reached=%v, got %d, want %d (%s)", point, hit, cmd.ProcessState.ExitCode(), want, strings.Join(lines, " "))
	}
	t.Logf("observed %s, exit %d", point, want)
}
