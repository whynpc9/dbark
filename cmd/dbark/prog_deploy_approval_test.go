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
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

const (
	netName   = "dbo.fn_net"
	totalName = "dbo.fn_total"
)

func (f *programFixture) draft(t *testing.T, object, sql, cases string) {
	t.Helper()
	agent, task, out := f.a.Next(t, "scripted-agent")
	if out.Code != 0 || task.Claim == "" || task.Name != "[dbo].["+strings.TrimPrefix(object, "dbo.")+"]" {
		t.Fatal("unexpected task", task.Name, out.Code)
	}
	agent.Write(t, object, "tests/cases.yaml", cases)
	agent.Write(t, object, "disposition.json", `{"format_version":1,"strategy":"translate","differences":[]}`)
	agent.Write(t, object, "notes.md", "self-reported-marker")
	agent.Write(t, object, "provenance.json", `{"format_version":1,"agent":"scripted","model":"none","skill_version":"fixture","iterations":1}`)
	attempt := agent.Translate(t, object, sql)[0]
	if attempt.Lint.Code != 0 || attempt.Compile == nil || attempt.Compile.Code != 0 {
		t.Fatal("draft did not compile")
	}
	if object == netName {
		out := agent.Gate(t, f.config("test", object, "--side", "source")...)
		var one sideResult
		if out.Code != 0 || json.Unmarshal([]byte(out.Stdout), &one) != nil || !one.Diagnostic || one.State != "compiled" {
			t.Fatal("one side promoted the draft")
		}
		if out := agent.Gate(t, "review", object); out.Code != 0 {
			t.Fatal("review of a diagnosis")
		}
		raw, err := artifact.ReadPrivate(agent.Workspace(t, object), workspace.ReviewFile, 32<<20)
		var d review.Document
		if err != nil || artifact.Decode(raw, &d) != nil || d.Test != nil || d.Binding.TestResultHash != "" || !slices.Contains(d.Risks, "not_tested") {
			t.Fatal("one side entered the review as a completed test")
		}
	}
	out = agent.Gate(t, f.config("test", object)...)
	if out.Code != 0 {
		t.Fatalf("case failure for %s, %d (%s)", object, out.Code, out.Stderr)
	}
	if out := agent.Gate(t, "approve", object, "--approver", "agent"); out.Code != 2 {
		t.Fatal("agent token accepted")
	}
	if out := agent.Gate(t, "release", object); out.Code != 0 {
		t.Fatal("claim not released")
	}
}

func (f *programFixture) review(t *testing.T, object string) review.Document {
	t.Helper()
	v := f.run(t, 0, "review", object)
	dir := f.a.Workspace(t, object)
	raw, err := artifact.ReadPrivate(dir, workspace.ReviewFile, 32<<20)
	var d review.Document
	if err != nil || artifact.Decode(raw, &d) != nil || d.ReviewHash != v["review_hash"] || d.Source == "" || d.Target == "" || d.Test == nil || !d.Test.Passed() ||
		d.Lint == nil || d.Compile == nil || !d.Compile.Passed() || len(d.TestFiles) == 0 || d.Test.SourceSide != difftest.SourceTwin ||
		d.Audit.Origin != "self_reported" || d.Disposition.Strategy != "translate" || len(d.Risks) == 0 {
		t.Fatal("incomplete private report")
	}
	md, err := artifact.ReadPrivate(dir, workspace.ReviewMD, 32<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"源端代码", "目标代码", "self_reported", "未覆盖分支", "风险", "差分结果", "静态检查", "目录回读", "源端测试执行侧", difftest.SourceTwin, d.ReviewHash} {
		if !strings.Contains(string(md), part) {
			t.Fatal("review section missing")
		}
	}
	for _, document := range []string{string(raw), string(md)} {
		for _, marker := range []string{"call: {arguments:", "amount: 80", `"kind": "value"`, "fixture-secret", samples.File, "sample-approval-description", "ciphertext_sha256"} {
			if strings.Contains(document, marker) {
				t.Fatal("review contained private data")
			}
		}
		if d.Safety.SecretScan.Limitation == "" || !strings.Contains(document, d.Safety.SecretScan.Limitation) ||
			!strings.Contains(document, d.Safety.FixtureMode) || !strings.Contains(document, d.Safety.SampleApproval) {
			t.Fatal("missing scanner limitation or fixture policy")
		}
		if d.Safety.Sensitive && (!strings.Contains(document, "real_samples_sensitive_workspace") ||
			!strings.Contains(document, d.Safety.SampleApprovalHash)) {
			t.Fatal("missing sensitive workspace approval summary")
		}
		if d.Safety.SecretScan.ReviewRequired && (!strings.Contains(document, "suspected_secrets_flagged") ||
			!strings.Contains(document, "疑似凭据")) {
			t.Fatal("missing suspected-secret warning")
		}
	}
	return d
}

func (f *programFixture) approval(t *testing.T, object string, d review.Document, method string) {
	t.Helper()
	var r review.Record
	data, err := artifact.ReadPrivate(f.a.Workspace(t, object), workspace.ResultFile("approve"), 1<<20)
	if err != nil || artifact.Decode(data, &r) != nil || r.Check(d.Binding) != nil || r.Method != method || r.TestResultHash != d.Test.ResultHash || r.TargetSQLHash != artifact.SHA256([]byte(d.Target)) {
		t.Fatal("decision did not bind the reviewed evidence")
	}
}

func (f *programFixture) expectState(t *testing.T, object, state, final string) {
	t.Helper()
	v := f.run(t, 0, "status", object)
	item := v["items"].([]any)[0].(map[string]any)
	if item["state"] != state || item["final_status"] != final {
		t.Fatalf("%s got state %s and disposition %s (%s)", object, item["state"], item["final_status"], item["reason"])
	}
}

func (f *programFixture) prepareApprovals(t *testing.T) {
	t.Helper()
	ids := f.branches(t, netName)
	if len(ids) != 2 {
		t.Fatal("unexpected branch count")
	}
	f.draft(t, netName, goodNet, suiteText(netName, ids, corpus[0].cases))
	f.run(t, 3, "bundle")
	f.run(t, 2, "approve", netName, "--approver", "fixture")
	f.run(t, 2, "approve", netName, "--approver", "fixture", "--yes")
	f.run(t, 2, "approve", netName, "--approver", "fixture", "--signing-key", f.key)
	d := f.review(t, netName)
	if d.Audit.Format != "valid" || d.Audit.Notes != "self-reported-marker" {
		t.Fatal("missing agent audit")
	}
	f.terminal(t, 2, "name to approve: ", "wrong", "approve", netName, "--approver", "operator")
	f.terminal(t, 2, "name to approve: ", d.Name+"\nwrong", "approve", netName, "--approver", "operator")
	// Other commands can continue while a person reads the prompt. A
	// successful answer does not authorize changes made during that time.
	var restoreReview func()
	changed := f.bin.RunTTYWith(t, f.dir, f.env, "name to approve: ", func() string {
		f.operator(t, 0, "report", "--wait", "0s")
		restoreReview = appendTo(t, filepath.Join(f.a.Workspace(t, netName), workspace.ReviewMD), "alteration")
		return d.Name + "\n" + d.ReviewHash
	}, "prog", "approve", netName, "--approver", "operator")
	f.data.safe(t, changed.Stdout+changed.Stderr)
	if restoreReview == nil || changed.Code != 7 {
		t.Fatal("concurrent review change was not refused", changed.Code)
	}
	restoreReview()
	// A terminal without the independent operator secret is insufficient.
	out := f.bin.RunTTY(t, f.dir, f.a.Env, "name to approve: ", d.Name+"\n"+d.ReviewHash, "prog", "approve", netName, "--approver", "agent")
	f.data.safe(t, out.Stdout+out.Stderr)
	if out.Code != 7 {
		t.Fatal("unprivileged TTY approved", out.Code)
	}
	f.terminal(t, 0, "name to approve: ", d.Name+"\n"+d.ReviewHash, "approve", netName, "--approver", "operator")
	f.approval(t, netName, d, review.Interactive)
	if r := f.diagnose(t, 0, f.only("target"), "target", netName); r.State != "approved" {
		t.Fatal("single-side diagnosis revoked an approval")
	}
	f.approval(t, netName, d, review.Interactive)
	f.a.Write(t, netName, "provenance.json", `{"approve":true}`)
	f.a.Write(t, netName, "notes.md", "changed self-reported-marker")
	again := f.review(t, netName)
	if again.Audit.Format != "invalid" || again.ReviewHash != d.ReviewHash {
		t.Fatal("agent audit changed the decision")
	}
	f.expectState(t, netName, "approved", "blocked")
	// Exercise lasting revocation and the reporting of a real uncovered branch.
	f.a.Write(t, netName, "tests/cases.yaml", suiteText(netName, ids, corpus[0].cases, "rounds", "no-amount"))
	f.expectState(t, netName, "drafting", "blocked")
	f.run(t, 3, "bundle")
	f.a.Write(t, netName, "tests/cases.yaml", suiteText(netName, ids, corpus[0].cases))
	f.expectState(t, netName, "drafting", "blocked")
	f.a.Write(t, netName, "tests/cases.yaml", suiteText(netName, ids, corpus[0].cases, "rounds", "no-amount"))
	f.compile(t, netName, goodNet)
	if r := f.test(t, 6, netName); !slices.Equal(r.Uncovered, ids[1:]) {
		t.Fatal("removed cases still cover the branch")
	}
	f.terminal(t, 0, "to confirm: ", d.Name, "waive", netName, "--branch", ids[1], "--reason", "explicit fixture coverage decision")
	if r := f.test(t, 0, netName); r.Coverage != "waived" {
		t.Fatal("missing waiver")
	}
	d = f.review(t, netName)
	if !slices.Equal(d.Uncovered, ids[1:]) || len(d.Waivers) != 1 || !slices.Contains(d.Risks, "uncovered_branch_waived") {
		t.Fatal("waiver hid an uncovered branch")
	}
	f.terminal(t, 2, "branch id to accept: ", "no", "approve", netName, "--approver", "operator")
	f.terminal(t, 0, "branch id to accept: ", ids[1]+"\n"+d.Name+"\n"+d.ReviewHash, "approve", netName, "--approver", "operator")
	f.approval(t, netName, d, review.Interactive)

	totalCases := []corpusCase{
		{"missing", "call: {arguments: {id: 7}}"},
		{"discount", `fixture:
  dbo.Orders:
  - {id: 7, amount: 80, rate: 0.25}
  - {id: 9, amount: 14, rate: 0}
call: {arguments: {id: 7}}`},
	}
	f.draft(t, totalName, goodTotal, suiteText(totalName, nil, totalCases))
	f.makeSensitive(t, totalName)
	f.compile(t, totalName, goodTotal)
	f.test(t, 0, totalName)
	if v := f.run(t, 0, "bundle"); v["units"] != float64(1) {
		t.Fatal("bundled unapproved caller")
	}
	d = f.review(t, totalName)
	if !d.Test.Withheld || !d.Safety.Sensitive || d.Safety.FixtureMode != samples.ModeRealApproved ||
		d.Safety.SampleApproval != "approved" || !review.Digest(d.Safety.SampleApprovalHash) ||
		d.Safety.SampleApprovalHash != d.Context.Fixtures.ApprovalHash || !slices.Contains(d.Risks, "sensitive_workspace") {
		t.Fatal("sensitive review lost the existing sample approval")
	}
	args := []string{"approve", totalName, "--approver", "signer", "--expected-review-hash", d.ReviewHash, "--signing-key"}
	wrong := slices.Clone(args)
	wrong[5] = strings.Repeat("0", 64)
	f.run(t, 7, append(wrong, f.key)...)
	inside := filepath.Join(f.a.Workspace(t, totalName), "agent.seed")
	writeFile(t, inside, []byte("not-a-key"))
	f.run(t, 7, append(args, inside)...)
	if err := os.Chmod(f.key, 0644); err != nil {
		t.Fatal(err)
	}
	f.run(t, 7, append(args, f.key)...)
	if err := os.Chmod(f.key, 0600); err != nil {
		t.Fatal(err)
	}
	// Refuse a review file changed after handoff, even with a valid key.
	restore := appendTo(t, filepath.Join(f.a.Workspace(t, totalName), workspace.ReviewMD), "alteration")
	f.run(t, 7, append(args, f.key)...)
	restore()
	f.a.Write(t, totalName, "provenance.json", "malformed self-reported-marker")
	f.run(t, 0, append(args, f.key)...)
	f.approval(t, totalName, d, review.Signed)
	f.diagnose(t, 0, f.only("source"), "source", totalName)
	f.approval(t, totalName, d, review.Signed)
	f.run(t, 7, "bundle")
	f.run(t, 7, "bundle", "--trusted-signer", strings.Repeat("0", 64))
	f.bundle(t)
	orig := f.plan.Hash
	f.a.Write(t, totalName, "notes.md", "untrusted note changed")
	f.bundle(t)
	if orig != f.plan.Hash {
		t.Fatal("audit text changed plan")
	}
	if v := f.run(t, 3, "next"); v["status"] != "queue_blocked" {
		t.Fatal("approval offered as an agent gate")
	}
}

// Existing draft files must be private before an operator can authorize
// samples. No business data or key is supplied to the scripted agent.
func (f *programFixture) makeSensitive(t *testing.T, object string) {
	t.Helper()
	dir := f.a.Workspace(t, object)
	for _, file := range []string{"target.sql", "notes.md", "disposition.json", "provenance.json", "tests/cases.yaml"} {
		if err := os.Chmod(filepath.Join(dir, file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.terminal(t, 0, "confirm real sample rows: ", "[dbo].[fn_total]", "workspace", "sample", object, "--config", "migration.yaml", "--reason", "sample-approval-description", "--limit", "1")
	if info, err := os.Stat(filepath.Join(dir, samples.File)); err != nil || info.Size() == 0 {
		t.Fatal("no encrypted sample in the sensitive fixture")
	}
}

func (f *programFixture) checkDelivery(t *testing.T) {
	t.Helper()
	f.expectState(t, netName, "verified_after_deploy", "migrated_verified")
	f.expectState(t, totalName, "verified_after_deploy", "migrated_verified")
	f.run(t, 0, "report")
	raw := readFile(t, f.data.file("prog/prog-report.json"))
	f.data.safe(t, raw)
	var r struct {
		Queue    map[string]int
		Programs deploy.Checklist `json:"programmability"`
	}
	if json.Unmarshal([]byte(raw), &r) != nil || r.Programs.PlanHash != f.plan.Hash || r.Queue["done"] != 2 || r.Queue["excluded"] != 2 {
		t.Fatal("incorrect queue summary")
	}
	final := map[string]int{}
	for _, o := range r.Programs.Objects {
		final[o.Final]++
	}
	if final[deploy.Verified] != 2 || final[deploy.Excluded] != 1 || final[deploy.Moved] != 1 || final[deploy.Blocked] != 1 {
		t.Fatal("incorrect final dispositions", final)
	}
}
