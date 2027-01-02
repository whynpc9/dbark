//go:build dm8

package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/verify"
)

// A lost CREATE reply is different from killing the process. The real
// gateway drops the server response after the statement handle exchange.
func TestDeployProgramsLostReply(t *testing.T) {
	f := programSetup(t)
	f.dm.Admin(t, grantPrograms)
	f.draft(t, netName, goodNet, suiteText(netName, f.branches(t, netName), corpus[0].cases))
	f.approveNet(t)
	f.offline = true
	f.data.hash = f.data.exportPackage(t, "offline")
	f.data.env = append(f.data.env, "SRC35=", "TWIN35=", "BOX35=", "WIT35=")
	f.data.cli(t, 0, f.data.importArgs("run")...)
	verification := []string{"verify", "--run-dir", "run", "--package", "offline"}
	f.data.cli(t, 0, verification...)
	// A changed approved file cannot be executed, even if nothing in the
	// protected run has changed. Restoring it cannot revive the decision.
	restore := appendTo(t, filepath.Join(f.a.Workspace(t, netName), "target.sql"), "\n")
	f.operator(t, 3, f.deployment()...)
	restore()
	f.expectState(t, netName, "drafting", "blocked")
	f.dm.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='FUNCTION')`)
	f.compile(t, netName, goodNet)
	f.test(t, 0, netName)
	f.approveNet(t)
	f.env = f.data.env // No source, twin or sandbox on the deployment host.
	id := f.plan.DAG[0]
	f.route()
	f.pauseAt(t, "before_prog_send_"+id, func() {
		if err := f.proxy.ArmAfterSetup(); err != nil {
			t.Fatal(err)
		}
	}, 5)
	if !f.proxy.Dropped() {
		t.Fatal("no server reply was dropped")
	}
	f.assertNotReady(t)
	f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='fn_net' AND STATUS='VALID')
		AND EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+id+`' AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL)`)
	f.dm.Admin(t, `CREATE TABLE DBARK_BUSINESS.FIRST_ID AS SELECT OBJECT_ID AS INITIAL_ID FROM DBA_OBJECTS
		WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='fn_net';`)
	f.operator(t, 0, f.deployment()...)
	f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS S JOIN DBARK_BUSINESS.FIRST_ID P ON S.PHYSICAL_ID=P.INITIAL_ID
		WHERE S.STEP_ID='`+id+`' AND S.STEP_STATE='EXPECTED') AND DBARK_PROBE."fn_net"(80,0.25)=60`)
	f.data.cli(t, 0, verification...)
	var report verify.Report
	if artifact.Decode([]byte(readFile(t, f.data.file("run/verify.json"))), &report) != nil ||
		report.SourceProof != "sealed_independent_scan" || report.CaptureHash != f.data.hash {
		t.Fatal("no independent package verification")
	}
	f.assertReport(t, report)
	t.Log("lost reply recovered the marked, valid original object without repeating CREATE")
	// An attacker cannot replace the protected program scope or use a
	// prepared proof in another namespace. No such error may allow DDL.
	evidence := f.data.file("run/programs.enc")
	raw, err := os.ReadFile(evidence)
	if err != nil {
		t.Fatal(err)
	}
	changed := append([]byte{}, raw...)
	changed[len(changed)-1] ^= 1
	writeFile(t, evidence, changed)
	f.operator(t, 7, f.deployment()...)
	f.data.cli(t, 7, verification...)
	writeFile(t, evidence, raw)
	// A physical replacement after publication must never be accepted.
	f.dm.Admin(t, dropForeign+"\n"+foreignFunction)
	if out := f.operator(t, 7, f.deployment()...); !strings.Contains(out.Stderr, "conflicting") {
		t.Fatal("receipt accepted a replacement")
	}
	f.dm.AssertSQL(t, `DBARK_PROBE."fn_net"(3)=63`)
	f.assertNotReady(t)
	f.expectState(t, netName, "approved", "blocked")
	f.data.cli(t, 7, verification...)
	f.assertNotReady(t)
}

func (f *programFixture) approveNet(t *testing.T) {
	t.Helper()
	d := f.review(t, netName)
	f.run(t, 0, "approve", netName, "--approver", "operator", "--expected-review-hash", d.ReviewHash, "--signing-key", f.key)
	f.run(t, 0, "bundle", "--trusted-signer", f.signer)
	var p deploy.Plan
	if artifact.Decode([]byte(readFile(t, f.data.file("prog/prog-plan.json"))), &p) != nil || len(p.Units) != 1 {
		t.Fatal("unapproved object in bundle")
	}
	f.plan = p
}

// A correctly signed plan was checked before the run was admitted. A
// subsequent edit at the actual DDL boundary must still be refused.
func TestDeployProgramsChangedAfterIntent(t *testing.T) {
	f := programSetupSource(t, strings.Replace(progSource, "/* NEVER_LOG_35 */", "/* password=fixture-secret */", 1))
	f.dm.Admin(t, grantPrograms)
	f.draft(t, netName, goodNet, suiteText(netName, f.branches(t, netName), corpus[0].cases))
	d := f.review(t, netName)
	if !d.Safety.SecretScan.ReviewRequired || len(d.Safety.SecretScan.Findings) == 0 || !strings.Contains(d.Source, "疑似凭据") {
		t.Fatal("suspected credentials missing from the review")
	}
	// Approval must visit the registered sandbox again, even though the
	// sealed, previously successful test result still looks current.
	f.dm.Admin(t, `CREATE TABLE "DBARK_SANDBOX"."FOREIGN"(A INT);`)
	f.run(t, 3, "approve", netName, "--approver", "operator", "--expected-review-hash", d.ReviewHash, "--signing-key", f.key)
	f.expectState(t, netName, "tested", "blocked")
	f.dm.Admin(t, `DROP TABLE "DBARK_SANDBOX"."FOREIGN";`)
	f.approveNet(t)
	f.loadData(t)
	f.data.verify(t, 0)
	var restore func()
	id := f.plan.DAG[0]
	target := filepath.Join(f.a.Workspace(t, netName), "target.sql")
	f.pauseAt(t, "before_prog_create_"+id, func() {
		restore = appendTo(t, target, "\n")
	}, 7)
	restore()
	f.assertNotReady(t)
	f.expectState(t, netName, "drafting", "blocked")
	f.operator(t, 3, f.deployment()...)
	f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+id+`' AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL)
		AND NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='FUNCTION')`)
}
