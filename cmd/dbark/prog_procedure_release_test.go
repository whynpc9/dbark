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
	schema := base + adjust + divisionSource + `CREATE TABLE dbo.Journal (id int NOT NULL PRIMARY KEY, qty int NOT NULL)
GO
CREATE PROCEDURE dbo.p_summary AS
BEGIN
 SELECT dbo.fn_net(amount, rate) AS TOTAL FROM dbo.Orders;
END
GO
CREATE PROCEDURE dbo.p_commit` + strings.ReplaceAll(commit, "Ledger", "Journal")
	f := programSetupObjects(t, programSetupSpec{source: schema, tables: 4, exclusions: 7, twin: true, objects: []string{netName, adjusted, committed, only, divisionName}})
	f.private = append(f.private, "PRIVATE_IMPACT_38")
	f.data.private = f.private

	t.Log("two independently approved differences under one catalog entry")
	f.approveDivision(t)
	t.Log("manual procedure, exact exception and independent testing strategy")
	adjustCases := procedureSuite(t, f.diffRun, adjusted, procCases[0].cases)
	adjustCases = strings.Replace(adjustCases, "[{code: 2}, {code: null}, {code: 2}, {code: 1}]",
		"[{id: 1, code: 2}, {id: 2, code: null}, {id: 3, code: 2}, {id: 4, code: 1}]", 1)
	f.a.Write(t, adjusted, "tests/cases.yaml", adjustCases)
	scopedProcedureReview(t, f.diffRun, func() {
		item := f.run(t, 0, "status", adjusted)["items"].([]any)[0].(map[string]any)
		if item["queue"] != "human" || item["pending_testing_strategies"] == nil || item["final_status"] != deploy.Blocked {
			t.Fatal("pending manual risk hidden from status")
		}
		d := f.review(t, adjusted)
		md := readFile(t, filepath.Join(f.a.Workspace(t, adjusted), workspace.ReviewMD))
		if d.Binding.VerificationMode != "pending" || !slices.Equal(d.Test.PendingStrategies, []string{"multiple_result_sets"}) ||
			!strings.Contains(md, "尚未逐项确认的测试策略") || !strings.Contains(md, "**目录外的新差异（novel）**") {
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
	if strings.Contains(readFile(t, filepath.Join(f.a.Workspace(t, adjusted), workspace.ReviewMD)), "尚未逐项确认的测试策略") {
		t.Fatal("approved strategy still pending in the private review")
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
	if v := f.run(t, 0, f.deployment()...); v["compiled_only"] != float64(1) || v["warning"] != disposition.Untested {
		t.Fatal("missing deployment warning")
	}
	f.dm.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS S JOIN DBA_OBJECTS O ON O.OWNER='DBARK_PROBE' AND O.OBJECT_ID=S.PHYSICAL_ID
		WHERE S.STEP_STATE='EXPECTED' AND O.OBJECT_TYPE='PROCEDURE' AND O.STATUS='VALID')=4`)
	f.expectState(t, adjusted, "verified_after_deploy", deploy.Verified)
	f.expectState(t, committed, "verified_after_deploy", deploy.Verified)
	f.expectState(t, divisionName, "verified_after_deploy", deploy.Verified)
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
	v := f.run(t, 0, "review", obj, "--compiled-only")
	if v["verification_mode"] != disposition.CompiledOnly || v["warning"] != disposition.Untested {
		t.Fatal("missing review warning")
	}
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
	v = f.run(t, 0, append(args, "--compiled-only")...)
	if v["verification_mode"] != disposition.CompiledOnly || v["warning"] != disposition.Untested {
		t.Fatal("missing approval warning")
	}
	if _, err := os.Stat(filepath.Join(root, workspace.ResultFile("test"))); !os.IsNotExist(err) {
		t.Fatal("compiled_only created test evidence")
	}
	f.expectState(t, obj, "approved", deploy.Blocked)
}

func (f *programFixture) procedureBundle(t *testing.T) {
	t.Helper()
	v := f.run(t, 0, "bundle", "--trusted-signer", f.signer)
	if v["compiled_only"] != float64(1) || v["warning"] != disposition.Untested {
		t.Fatal("missing bundle warning")
	}
	raw := []byte(readFile(t, f.data.file("prog/prog-plan.json")))
	f.data.safe(t, string(raw))
	p := &f.plan
	if artifact.Decode(raw, p) != nil || p.Hash != v["prog_plan_hash"] || p.PlanHash != f.hash || p.Check(raw, p.Hash) != nil || len(p.Units) != 5 {
		t.Fatal("invalid deployment plan")
	}
	var leaf string
	for _, u := range p.Ordered() {
		if u.Name == "fn_net" {
			leaf = u.StableID
		}
		if !u.Conditions.Valid() || u.Name == "p_summary" && (leaf == "" || !slices.Equal(u.Needs, []string{leaf}) || u.Conditions.Mode != disposition.CompiledOnly) ||
			u.Name == "p_adjust" && !slices.Equal(u.Conditions.Differences, []string{"novel"}) ||
			u.Name == "p_divide" && (!slices.Equal(u.Conditions.Differences, []string{"integer_division"}) || len(u.Conditions.Decisions) != 2) {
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

// No source twin exists in this run. The approval process receives the
// sandbox and signing authority only, with all other endpoints absent.
func TestDeployProgramsUntestedWithoutTwin(t *testing.T) {
	const object, name = "dbo.p_clear", "[dbo].[p_clear]"
	base, _, _ := strings.Cut(progSource, "CREATE FUNCTION dbo.fn_net")
	source := base + `CREATE PROCEDURE dbo.p_clear AS BEGIN DELETE FROM dbo.Orders; END
GO
`
	f := programSetupObjects(t, programSetupSpec{source: source, tables: 1, exclusions: 3, objects: []string{object}})
	f.compile(t, object, `CREATE PROCEDURE "p_clear" AS BEGIN DELETE FROM "Orders"; END;`)
	if _, err := os.Stat(filepath.Join(f.dir, "prog", workspace.TwinDir, "registration.json")); !os.IsNotExist(err) {
		t.Fatal("unexpected twin registration")
	}
	before := f.env
	f.env = append(slices.Clone(before), "SRC35=", "DST35=", "TWIN35=", "WIT35=")
	confirmConsent(t, f.diffRun, object, 0, disposition.Untested+" "+name+"\n", "--compiled-only")
	item := f.run(t, 0, "status", object)["items"].([]any)[0].(map[string]any)
	if item["state"] != "compiled" || item["queue"] != "human" || item["next_gate"] != "approve" {
		t.Fatal("untested decision exposed to automatic dispatch")
	}
	v := f.run(t, 0, "review", object, "--compiled-only")
	h, _ := v["review_hash"].(string)
	if !review.Digest(h) || v["warning"] != disposition.Untested {
		t.Fatal("missing untested review")
	}
	f.terminal(t, 0, "Type the exact item: ", disposition.Untested+"\n"+name+"\n"+h,
		"approve", object, "--approver", "operator", "--compiled-only")
	f.expectState(t, object, "approved", deploy.Blocked)
	f.run(t, 0, "bundle")
	data := []byte(readFile(t, f.data.file("prog/prog-plan.json")))
	if artifact.Decode(data, &f.plan) != nil || len(f.plan.Units) != 1 || f.plan.Units[0].Method != review.Interactive ||
		f.plan.Units[0].Conditions.Warning != disposition.Untested || f.plan.Units[0].ReviewHash != h {
		t.Fatal("untested TTY approval missing from bundle")
	}
	f.env = before
	f.loadData(t)
	f.data.verify(t, 0)
	f.dm.Admin(t, grantPrograms)
	f.operator(t, 0, f.deployment()...)
	f.expectState(t, object, "verified_after_deploy", disposition.CompiledOnly)
	// The procedure would remove all rows if approval or deployment were
	// to invoke it. Independent full verification must still match.
	f.dm.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."Orders")=2
		AND EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='p_clear' AND OBJECT_TYPE='PROCEDURE' AND STATUS='VALID')`)
	r := f.data.verify(t, 0)
	if r.Programmability == nil || len(r.Programmability.CompiledOnly) != 1 || r.Programmability.CompiledOnly[0].Final != disposition.CompiledOnly {
		t.Fatal("untested decision lost in independent verification")
	}
	if _, err := os.Stat(filepath.Join(f.a.Workspace(t, object), workspace.ResultFile("test"))); !os.IsNotExist(err) {
		t.Fatal("untested procedure acquired a test report")
	}
	f.a.Write(t, object, "tests/cases.yaml", "format_version: 2\n")
	f.expectState(t, object, "drafting", deploy.Blocked)
}
