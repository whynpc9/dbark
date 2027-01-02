package cli

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// consent is an additional, item-specific decision. It is never by itself a
// release approval. A claimed workspace cannot be approved by its agent.
func progConsent(c *progCall) int {
	name := c.flags.String("difference", "", "case with an exact observed difference")
	risk := c.flags.String("testing-strategy", "", "one manual triage reason")
	untested := c.flags.Bool("compiled-only", false, "accept the absence of differential tests")
	approver := c.flags.String("approver", "", "operator identity")
	reason := c.flags.String("reason", "", "why the proposed exception is acceptable")
	if !c.parse(1, 1) || c.claim != "" || !plainText(*approver) || !plainText(*reason) {
		return c.misuse()
	}
	kind, item := "", ""
	for _, choice := range []struct {
		active     bool
		kind, item string
	}{
		{*name != "", disposition.Behavior, *name}, {*risk != "", disposition.Testing, *risk}, {*untested, disposition.CompiledOnly, disposition.Untested},
	} {
		if choice.active {
			if kind != "" {
				return c.misuse()
			}
			kind, item = choice.kind, choice.item
		}
	}
	if kind == "" {
		return c.misuse()
	}
	prompt, ok := c.stderr.(*os.File)
	if !ok || c.stdin == nil || !term.IsTerminal(prompt.Fd()) || !term.IsTerminal(c.stdin.Fd()) {
		fmt.Fprintln(c.stderr, "prog consent requires an interactive terminal")
		return Usage
	}
	before, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	shown, what, code := c.consentRequest(before, kind, item)
	full := before.space.QualifiedName
	old := before.inputs[workspace.InConsents]
	before.Close()
	c.locks.Release(locks.Root)
	if code != OK {
		return code
	}
	answer := full
	if *untested {
		answer = disposition.Untested + " " + full
	}
	fmt.Fprintf(prompt, "Review %s for %s\n%s\nCatalog %s v%d, scope %s\n", kind, full, what, shown.Basis.Route, shown.Basis.Catalog, shown.Scope)
	fmt.Fprintf(prompt, "Type %s to confirm: ", answer)
	line, err := bufio.NewReader(c.stdin).ReadString('\n')
	if err != nil || strings.TrimRight(line, "\r\n") != answer {
		fmt.Fprintln(prompt, "not confirmed, nothing changed")
		return Usage
	}
	s, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer s.Close()
	q, _, code := c.consentRequest(s, kind, item)
	if code != OK {
		return code
	}
	if q != shown || full != s.space.QualifiedName || old != s.inputs[workspace.InConsents] {
		fmt.Fprintln(c.stderr, "the proposal changed during confirmation")
		return Unsafe
	}
	review, err := s.decisions()
	if err != nil {
		return c.fail(err, Unsafe)
	}
	data, err := review.Decisions.Confirm(q, *approver, *reason, time.Now())
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if err := s.space.Consent(data); err != nil {
		return c.fail(err, Unsafe)
	}
	if err := s.gather(); err != nil {
		return c.fail(err, Unsafe)
	}
	return c.emit(struct {
		stateResult
		Kind string `json:"kind"`
		Item string `json:"item"`
	}{s.state("prog_consent_recorded"), kind, item}, "recorded one decision. Release approval is still required", OK)
}

func (c *progCall) consentRequest(s *subject, kind, item string) (disposition.Request, string, int) {
	q := disposition.Request{Basis: s.decisionBasis(), Kind: kind, Item: item}
	stop := func(msg string) (disposition.Request, string, int) {
		fmt.Fprintln(c.stderr, msg)
		return q, "", Blocked
	}
	if code, stop := c.unsupported(s); stop {
		return q, "", code
	}
	if lint, err := s.check(); err != nil || s.registry == nil || !s.space.State.Reached(workspace.Compiled) || lint.Status != "lint_ok" {
		return stop("the proposal needs current lint and compile evidence")
	}
	r, err := s.decisions()
	if err != nil {
		return q, "", c.fail(err, Unsafe)
	}
	if kind == disposition.CompiledOnly {
		scope, ok := s.compiledOnlyScope(r.Proposal)
		if !ok {
			return stop("compiled_only requires an untested object with no cases, exceptions or test evidence")
		}
		q.Scope = scope
		return q, "未经差分测试。只能列入 compiled_only，不能计作 migrated_verified。", OK
	}
	if s.twin == nil || s.inputs[workspace.InSourceSide] != difftest.SourceTwin {
		return stop("a registered source twin is required")
	}
	t, err := c.trial(s, s.registry.Identity.Namespace, true)
	if err != nil {
		return q, "", c.fail(err, Blocked)
	}
	suite, _, err := s.suite(t.contract)
	if err != nil {
		return q, "", c.fail(err, Unsafe)
	}
	if len(suite.Findings) != 0 || !r.Proposal.Cases(suiteNames(suite)) {
		return stop("a valid suite must cover the proposed cases")
	}
	switch kind {
	case disposition.Testing:
		plan, ok := r.Proposal.ForRisk(item)
		if !ok {
			return stop("no testing strategy for this manual risk")
		}
		q.Scope = plan.Hash()
		return q, fmt.Sprintf("Review testing_strategy in disposition.json for risk %s, cases %s", plan.Risk, strings.Join(plan.Cases, ", ")), OK
	case disposition.Behavior:
		d, ok := r.Proposal.Difference(item)
		if !ok || t.contract.Private || s.space.Reason != "test_failed" {
			return stop("run the full suite with the proposed difference first")
		}
		report, err := s.testReport()
		if err != nil {
			return q, "", c.fail(err, Unsafe)
		}
		for _, k := range report.Cases {
			v := k.Difference
			if k.Name == item && k.Verdict == difftest.Differ && v != nil && v.ID == d.ID && v.Observation == d.Observation && v.Hash == d.Hash && v.Approval == "" {
				q.Scope, q.Report = d.Hash, report.ResultHash
				return q, fmt.Sprintf("Review impact in disposition.json. Accept %s for case %s, observation %s only.", d.ID, d.Case, d.Observation), OK
			}
		}
	}
	return stop("the recorded behavior does not match this exact proposal")
}

func (s *subject) compiledOnlyScope(p disposition.Plan) (string, bool) {
	_, ran := s.space.Evidence["test"]
	if s.space.Object.Kind == inventory.Trigger || !s.space.State.Reached(workspace.Compiled) || ran || s.inputs[workspace.InTests] != "" || s.inputs[workspace.InResult] != "" ||
		s.inputs[workspace.InReadonlyApproval] != "" || s.inputs[workspace.InWaivers] != "" || len(p.Differences) != 0 || len(p.Testing) != 0 ||
		s.inputs[workspace.InObject] == "" || s.inputs[workspace.InDependencies] == "" || s.inputs[workspace.InTestDependencies] == "" {
		return "", false
	}
	raw, err := s.space.Read(workspace.ResultFile("compile"))
	if err != nil {
		return "", false
	}
	return artifact.SHA256(raw), true
}

func (s *subject) testReport() (difftest.Report, error) {
	var r difftest.Report
	if s.space.Result("test", &r) != nil || r.FormatVersion != difftest.ReportVersion || r.Rules != difftest.Rules ||
		r.CatalogVersion != disposition.CatalogVersion || r.StableID != s.space.StableID || !workspace.Matches("test", r.Inputs, s.inputs) ||
		r.SuiteHash != s.inputs[workspace.InTests] || r.SourceSHA256 != s.inputs[workspace.InSource] || r.TargetSHA256 != s.inputs[workspace.InTarget] ||
		!s.matchesSource(r, s.space.ReviewPrivacy().Sensitive) || r.Sandbox != s.inputs[workspace.InSandbox] ||
		!s.matchesTrigger(r.Trigger) || !r.ValidHash() {
		return r, artifact.ErrInvalid
	}
	return r, nil
}
