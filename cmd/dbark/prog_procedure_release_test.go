//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/verify"
)

// Exercise both approval modes in a single real data run. The committing
// procedure owns separate fixtures so that a physical rebuild does not
// invalidate the other object's approved table identities.
func TestDeployProgramsProcedures(t *testing.T) {
	const adjusted, committed, only = "dbo.p_adjust", "dbo.p_commit", "dbo.p_summary"
	base, _, _ := strings.Cut(progSource, "CREATE FUNCTION dbo.fn_total")
	adjust, _, _ := strings.Cut(procedureSource, "CREATE PROCEDURE dbo.p_failure")
	// Use a keyed table in the data run. The result stream still has
	// duplicates and NULL, and intentionally omits its fixture keys.
	adjust = strings.Replace(adjust, "Events (code int NULL)", "Events (id int NOT NULL PRIMARY KEY, code int NULL)", 1)
	_, tail, _ := strings.Cut(procedureSource, "CREATE PROCEDURE dbo.p_commit")
	commit, _, _ := strings.Cut(tail, "CREATE PROCEDURE dbo.p_count")
	schema := base + adjust + `CREATE TABLE dbo.Journal (id int NOT NULL PRIMARY KEY, qty int NOT NULL)
GO
CREATE PROCEDURE dbo.p_summary AS
BEGIN
 SELECT dbo.fn_net(amount, rate) AS TOTAL FROM dbo.Orders;
END
GO
CREATE PROCEDURE dbo.p_commit` + strings.ReplaceAll(commit, "Ledger", "Journal")
	f := programSetupObjects(t, schema, 4, 6, netName, adjusted, committed, only)
	f.private = append(f.private, "PRIVATE_IMPACT_38")
	f.data.private = f.private

	t.Log("manual procedure, exact exception and independent testing strategy")
	adjustCases := procedureSuite(t, f.diffRun, adjusted, procCases[0].cases)
	adjustCases = strings.Replace(adjustCases, "[{code: 2}, {code: null}, {code: 2}, {code: 1}]",
		"[{id: 1, code: 2}, {id: 2, code: null}, {id: 3, code: 2}, {id: 4, code: 1}]", 1)
	f.a.Write(t, adjusted, "tests/cases.yaml", adjustCases)
	scopedProcedureReview(t, f.diffRun, func() {
		d := f.review(t, adjusted)
		if d.Binding.VerificationMode != "pending" || !slices.Equal(d.Test.PendingStrategies, []string{"multiple_result_sets"}) {
			t.Fatal("incomplete testing strategy missing from review")
		}
		f.operator(t, 7, f.signArgs(adjusted, d)...)
		f.operator(t, 7, "review", adjusted, "--compiled-only")
	})
	d := f.review(t, adjusted)
	if d.Binding.VerificationMode != disposition.Tested || len(d.Items) != 2 || !slices.Equal(d.Binding.ApprovedDifferences, []string{"novel"}) ||
		d.Test.Cases[0].Difference == nil || d.Test.Cases[0].Difference.Approval == "" {
		t.Fatal("review did not bind observed behavior and strategy")
	}
	args := f.signArgs(adjusted, d)
	f.operator(t, 3, args[:len(args)-2]...)
	f.operator(t, 7, append(args, "--production-readonly")...)
	f.operator(t, 0, args...)
	f.approval(t, adjusted, d, review.Signed)
	f.expectState(t, adjusted, "approved", deploy.Blocked)

	t.Log("committing procedure, replay with fresh physical table identities")
	cases := procedureSuite(t, f.diffRun, committed, procCases[2].cases)
	f.a.Write(t, committed, "tests/cases.yaml", strings.ReplaceAll(cases, "Ledger", "Journal"))
	f.a.Write(t, committed, "disposition.json", `{"format_version":2,"strategy":"translate","reason":"check transaction","differences":[],"testing_strategy":[{"risk":"transaction_control","plan":"check both commits and persisted rows","cases":["durable","empty"]}]}`)
	f.compile(t, committed, strings.ReplaceAll(goodCommit, "Ledger", "Journal"))
	confirmConsent(t, f.diffRun, committed, 0, "[dbo].[p_commit]\n", "--testing-strategy", "transaction_control")
	f.test(t, 0, committed)
	d = f.review(t, committed)
	if len(d.Items) != 1 || !d.Test.Cases[0].TargetRebuilt || !d.Test.Cases[1].TargetRebuilt {
		t.Fatal("missing trusted rebuild observation")
	}
	f.operator(t, 0, f.signArgs(committed, d)...)
	var record review.Record
	raw, err := artifact.ReadPrivate(f.a.Workspace(t, committed), workspace.ResultFile("approve"), 1<<20)
	if err != nil || artifact.Decode(raw, &record) != nil || record.Rebuild == nil || record.Rebuild.ReviewHash != d.ReviewHash ||
		record.Rebuild.Dependencies != d.Compile.Inputs[workspace.InDependencies] || record.EvidenceHash == d.Binding.EvidenceHash ||
		record.TestResultHash != d.Binding.TestResultHash || record.Check(record.Binding) != nil {
		t.Fatal("missing reviewed and repeated physical evidence")
	}
	f.expectState(t, committed, "approved", deploy.Blocked)

	t.Log("explicit opt-in to an untested compile and dependency admission")
	f.compile(t, netName, goodNet)
	f.compile(t, only, `CREATE PROCEDURE "p_summary" AS BEGIN SELECT "fn_net"("amount", "rate") AS TOTAL FROM "Orders"; END;`)
	f.operator(t, 7, "review", only, "--compiled-only")
	confirmConsent(t, f.diffRun, only, 2, "[dbo].[p_summary]\n", "--compiled-only")
	confirmConsent(t, f.diffRun, only, 0, "未经差分测试 [dbo].[p_summary]\n", "--compiled-only")
	f.approveUntested(t, only)
	f.operator(t, 3, "bundle", "--trusted-signer", f.signer)
	f.a.Write(t, netName, "tests/cases.yaml", suiteText(netName, f.branches(t, netName), corpus[0].cases))
	f.test(t, 0, netName)
	f.operator(t, 0, f.signArgs(netName, f.review(t, netName))...)
	f.procedureBundle(t)
	f.loadData(t)
	if !f.data.verify(t, 0).ReadyForCutover {
		t.Fatal("data-only precondition failed")
	}
	f.dm.Admin(t, grantPrograms)
	t.Log("kill immediately after real procedure DDL and resume without replacing the object")
	for _, u := range f.plan.Ordered() {
		if u.Kind != inventory.Procedure {
			continue
		}
		f.pauseAt(t, "after_prog_create_"+u.StableID, nil, -1)
		f.assertNotReady(t)
		f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='`+u.Name+`' AND OBJECT_TYPE='PROCEDURE' AND STATUS='VALID')
			AND EXISTS (SELECT 1 FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+u.StableID+`' AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL)`)
	}
	f.operator(t, 0, f.deployment()...)
	f.dm.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS S JOIN DBA_OBJECTS O ON O.OWNER='DBARK_PROBE' AND O.OBJECT_ID=S.PHYSICAL_ID
		WHERE S.STEP_STATE='EXPECTED' AND O.OBJECT_TYPE='PROCEDURE' AND O.STATUS='VALID')=3`)
	f.expectState(t, adjusted, "verified_after_deploy", deploy.Verified)
	f.expectState(t, committed, "verified_after_deploy", deploy.Verified)
	f.expectState(t, only, "verified_after_deploy", disposition.CompiledOnly)
	f.checkProcedureReports(t)
}

func (f *programFixture) signArgs(object string, d review.Document) []string {
	args := []string{"approve", object, "--approver", "operator", "--expected-review-hash", d.ReviewHash, "--signing-key", f.key}
	for _, item := range d.Items {
		args = append(args, "--approve-item", item.Hash)
	}
	return args
}

func (f *programFixture) approveUntested(t *testing.T, obj string) {
	t.Helper()
	f.run(t, 0, "review", obj, "--compiled-only")
	var d review.Document
	root := f.a.Workspace(t, obj)
	raw, err := artifact.ReadPrivate(root, workspace.ReviewFile, 32<<20)
	if err != nil || artifact.Decode(raw, &d) != nil || d.Test != nil || d.Binding.VerificationMode != disposition.CompiledOnly ||
		d.Binding.Warning != disposition.Untested || d.Binding.TestResultHash != "" || d.Binding.TestSuiteHash != "" || len(d.Items) != 1 ||
		!strings.Contains(readFile(t, filepath.Join(root, workspace.ReviewMD)), disposition.Untested) {
		t.Fatal("untested approval is not explicit")
	}
	args := f.signArgs(obj, d)
	f.operator(t, 3, args...)
	f.operator(t, 2, append(args, "--compiled-only", "--production-readonly")...)
	f.operator(t, 3, append(args[:len(args)-2:len(args)-2], "--compiled-only")...)
	f.terminal(t, 2, "Type the exact item: ", d.Name+"\n", "approve", obj, "--approver", "operator", "--compiled-only")
	f.operator(t, 0, append(args, "--compiled-only")...)
	if _, err := os.Stat(filepath.Join(root, workspace.ResultFile("test"))); !os.IsNotExist(err) {
		t.Fatal("compiled_only created test evidence")
	}
	f.expectState(t, obj, "approved", deploy.Blocked)
}

func (f *programFixture) procedureBundle(t *testing.T) {
	t.Helper()
	v := f.run(t, 0, "bundle", "--trusted-signer", f.signer)
	raw := []byte(readFile(t, f.data.file("prog/prog-plan.json")))
	f.data.safe(t, string(raw))
	p := &f.plan
	if artifact.Decode(raw, p) != nil || p.Hash != v["prog_plan_hash"] || p.PlanHash != f.hash || p.Check(raw, p.Hash) != nil || len(p.Units) != 4 {
		t.Fatal("invalid deployment plan")
	}
	var leaf string
	for _, u := range p.Ordered() {
		if u.Name == "fn_net" {
			leaf = u.StableID
		}
		if !u.Conditions.Valid() || u.Name == "p_summary" && (leaf == "" || !slices.Equal(u.Needs, []string{leaf}) || u.Conditions.Mode != disposition.CompiledOnly) ||
			u.Name == "p_adjust" && !slices.Equal(u.Conditions.Differences, []string{"novel"}) {
			t.Fatal("stale decision or missing deployment dependency")
		}
	}
}

func (f *programFixture) checkProcedureReports(t *testing.T) {
	t.Helper()
	var report struct {
		Programs deploy.Checklist `json:"programmability"`
	}
	out := f.operator(t, 0, "report", "--json")
	if json.Unmarshal([]byte(out.Stdout), &report) != nil {
		t.Fatal("malformed program report")
	}
	want := f.plan.Checklist(true)
	expect, _ := artifact.Hash(want)
	got, _ := artifact.Hash(report.Programs)
	if expect != got || len(want.CompiledOnly) != 1 || want.CompiledOnly[0].Warning != disposition.Untested ||
		want.CompiledOnly[0].Final != disposition.CompiledOnly || len(want.CompiledOnly[0].Differences) != 0 {
		t.Fatal("untested release missing from separate cutover listing")
	}
	check := func(r verify.Report) {
		t.Helper()
		h, _ := artifact.Hash(r.Programmability)
		if !r.ReadyForCutover || !r.ScopeComplete || r.Level != "full" || r.Coverage.Matched != 4 || h != expect {
			t.Fatal("independent verification did not reproduce the checked catalog")
		}
	}
	var published verify.Report
	if artifact.Decode([]byte(readFile(t, f.data.file("run/verify.json"))), &published) != nil {
		t.Fatal("invalid published report")
	}
	check(published)
	if err := os.Rename(f.data.file("prog"), f.data.file("removed")); err != nil {
		t.Fatal(err)
	}
	check(f.data.verify(t, 0))
	f.data.cli(t, 0, "cleanup", "--dry-run", "--include-verify-details", "--run-dir", "run")
}
