package difftest

import (
	"context"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

const branchVersion = outline.BranchIDVersion

// Repetitions is how often each case runs on each side. The production
// authorization signs this limit as well as the individual calls.
const Repetitions = 2

// Observed is one result in the private report.
type Observed struct {
	Effects   *EffectSummary `json:"effects,omitempty"`
	Isolation string         `json:"fixture_isolation,omitempty"` // cleanup record when procedure effects are withheld
	Kind      string         `json:"kind"`                        // value, null, error, timeout or outside_contract
	Value     string         `json:"value,omitempty"`
	ValueMAC  string         `json:"value_hmac_sha256,omitempty"`
	Category  string         `json:"category,omitempty"`
	Code      string         `json:"code,omitempty"`
	Message   string         `json:"message,omitempty"`
}

type CaseResult struct {
	Executed   []StatementCount `json:"executed,omitempty"`
	Difference *Difference      `json:"difference,omitempty"`
	Name       string           `json:"name"`
	File       string           `json:"file"`
	CaseSHA256 string           `json:"case_sha256"`
	Verdict    Verdict          `json:"verdict"`
	Reason     string           `json:"reason,omitempty"`
	Covers     []string         `json:"covers"`
	// Masked observations were accepted without comparing their value.
	Masked []string `json:"masked"`
	// Source and Target list each execution in order, and within the target
	// each way of calling.
	Source []Observed `json:"source"`
	Target []Observed `json:"target"`
}

// Report is the content of results/test.json. It can hold fixture values.
type Report struct {
	Trigger           *TriggerEvidence `json:"trigger,omitempty"`
	CatalogVersion    int              `json:"catalog_version"`
	PendingStrategies []string         `json:"pending_testing_strategies,omitempty"`
	FormatVersion     int              `json:"format_version"`
	Status            string           `json:"status"` // tested or test_failed
	Rules             string           `json:"rules"`
	StableID          string           `json:"stable_id"`
	SourceSide        string           `json:"source_side"`
	ReadonlyApproval  string           `json:"readonly_approval_hash,omitempty"`
	Twin              string           `json:"twin_registration_hash,omitempty"`
	Sandbox           string           `json:"sandbox_registration_hash,omitempty"`
	SourceSHA256      string           `json:"source_sha256"`
	TargetSHA256      string           `json:"target_sha256"`
	SuiteHash         string           `json:"test_suite_hash"`
	ResultHash        string           `json:"test_result_hash"`
	// Withheld suppresses values and driver text. Read-only production
	// reports additionally bind values to keyed digests, even on the target.
	Withheld bool           `json:"values_withheld,omitempty"`
	Counts   map[string]int `json:"counts"`
	// Reasons say why the object is not tested. Empty only on success.
	Reasons  []string         `json:"reasons"`
	Cases    []CaseResult     `json:"cases"`
	Coverage Coverage         `json:"coverage"`
	Findings []lint.Finding   `json:"findings"`
	Inputs   workspace.Inputs `json:"inputs"`
}

func (r Report) Passed() bool { return r.Status == "tested" }

// Run executes the suite. Without a valid suite it asks no server at all.
func (c *Contract) Run(ctx context.Context, s Suite, w Waivers, source, target Side) (Report, error) {
	r := Report{FormatVersion: ReportVersion, CatalogVersion: disposition.CatalogVersion, Status: "test_failed", Rules: Rules, StableID: c.StableID, SourceSide: SourceTwin,
		Twin: c.Twin, Sandbox: c.Sandbox, SourceSHA256: c.Outline.SourceSHA256, TargetSHA256: c.TargetSHA256, SuiteHash: s.Hash, Withheld: c.Private, Counts: map[string]int{}, Reasons: []string{}, Cases: []CaseResult{}, Findings: s.Findings}
	coverage := triggerCoverage{}
	if c.Trigger != nil {
		r.Trigger = c.triggerEvidence()
		if c.Procedure != nil || len(c.Parameters) != 0 || !r.Trigger.valid() {
			return Report{}, artifact.ErrInvalid
		}
	}
	protect, _ := source.(protectedSource)
	if _, wrong := target.(protectedSource); wrong {
		return Report{}, artifact.ErrInvalid
	}
	if protect != nil {
		r.SourceSide, r.ReadonlyApproval, r.Twin, r.Withheld = ProductionReadonly, protect.ReadonlyApprovalHash(), "", true
		if c.HasEffects() || len(c.Tables) != 0 || r.ReadonlyApproval == "" {
			return Report{}, artifact.ErrInvalid
		}
	}
	r.Coverage = c.coverage(s.Cases, w)
	r.PendingStrategies = c.Review.Decisions.Pending(c.Review.Basis, c.Review.Proposal, c.Review.ManualRisks)
	if len(s.Findings) > 0 {
		r.Reasons = append(r.Reasons, "invalid_suite")
		return r, r.seal()
	}
	for _, side := range []Side{source, target} {
		if err := side.Begin(ctx); err != nil {
			return r, err
		}
	}
	stopped := false
	for _, k := range s.Cases {
		var left, right []Outcome
		call := k.call()
		for range Repetitions {
			if stopped {
				break // the session of a runaway function is gone
			}
			// Alternate the sides, so that time passes between the repeats.
			for _, side := range []struct {
				Side
				list *[]Outcome
			}{{source, &left}, {target, &right}} {
				o, err := side.Run(ctx, call)
				if err != nil {
					return r, err
				}
				*side.list = append(*side.list, o)
				if stopped = first([]Outcome{o}) != nil; stopped {
					break
				}
			}
		}
		j := c.judge(k, left, right, c.clock(k), w.nondeterministic(k))
		v := CaseResult{Name: k.Name, File: k.File, CaseSHA256: k.Hash, Verdict: j.Verdict, Reason: j.Reason, Covers: k.Covers, Masked: j.Masked,
			Source: c.observed(k, left, protect, SourceOnly), Target: c.observed(k, right, protect, TargetOnly)}
		if protect == nil && (c.Review.Basis.Suite == s.Hash || c.Review.Basis.Suite == "") {
			c.consider(&v, k, left, right)
		}
		if c.Trigger != nil && v.Verdict == Equal && left[0].Results[0].Failure == nil {
			a, b := left[0].Results[0].Procedure, right[0].Results[0].Procedure
			coverage.record(k.DML, a.Affected, b.Affected)
			for i, d := range k.DML {
				v.Executed = append(v.Executed, StatementCount{d.Op, a.Affected[i]})
			}
		}
		if v.Masked == nil {
			v.Masked = []string{}
		}
		r.Cases = append(r.Cases, v)
		r.Counts[string(v.Verdict)]++
	}
	for _, side := range []Side{source, target} {
		if err := side.End(ctx); err != nil {
			return r, err
		}
	}
	r.Reasons = c.reasons(r)
	if c.Trigger != nil {
		r.Reasons = append(r.Reasons, coverage.reasons(c.Trigger)...)
	}
	if len(r.Reasons) == 0 {
		r.Status = "tested"
	}
	return r, r.seal()
}

// reasons is the whole gate. A case that could not be compared is as bad as
// one that differs.
func (c *Contract) reasons(r Report) []string {
	out := []string{}
	add := func(when bool, reason string) {
		if when {
			out = append(out, reason)
		}
	}
	add(len(r.Cases) == 0, "no_cases")
	add(r.Counts[string(Differ)] > 0, "cases_differ")
	add(r.Counts[string(Equal)]+r.Counts[string(EqualUnderApprovedDiff)]+r.Counts[string(Differ)] != len(r.Cases), "cases_not_comparable")
	for _, d := range c.Review.Proposal.Differences {
		if !slices.ContainsFunc(r.Cases, func(k CaseResult) bool {
			return k.Name == d.Case && k.Verdict == EqualUnderApprovedDiff && k.Difference != nil && k.Difference.Hash == d.Hash && k.Difference.ID == d.ID
		}) {
			out = append(out, "difference_not_confirmed")
			break
		}
	}
	add(c.Outline.Status != outline.Complete, "outline_partial")
	add(len(r.Coverage.Uncovered) > 0, "branches_uncovered")
	for _, d := range r.Coverage.Defaults {
		if len(d.Cases) == 0 {
			out = append(out, "default_not_exercised")
			break
		}
	}
	return out
}

func (c *Contract) observed(k Case, list []Outcome, protect protectedSource, side string) []Observed {
	out := []Observed{}
	failed := func(kind string, f *Failure) Observed {
		if c.HasEffects() {
			return Observed{Kind: kind, Category: f.Category}
		}
		return Observed{Kind: kind, Category: f.Category, Code: f.Code, Message: f.Message}
	}
	for _, o := range list {
		if o.Setup != nil {
			out = append(out, failed("fixture_refused", o.Setup))
		}
		for _, r := range o.Results {
			if c.HasEffects() && !r.Timeout {
				v := Observed{Kind: "procedure"}
				if c.Trigger != nil {
					v.Kind = "trigger"
				}
				if r.Failure != nil {
					v.Kind, v.Category = "error", r.Failure.Category
				}
				if s, ok := c.summary(k, r); ok {
					if c.Private {
						v.Isolation = s.Isolation
					} else {
						v.Effects = &s
					}
				} else {
					v.Kind = "outside_contract"
				}
				out = append(out, v)
				continue
			}
			switch {
			case r.Timeout:
				out = append(out, Observed{Kind: "timeout"})
			case r.Failure != nil:
				out = append(out, failed("error", r.Failure))
			case r.Invalid || !c.Returns.holds(r.Value):
				out = append(out, Observed{Kind: "outside_contract"})
			case r.Value == nil:
				out = append(out, Observed{Kind: "null"})
			default:
				out = append(out, Observed{Kind: "value", Value: c.Returns.text(r.Value)})
			}
		}
	}
	if c.Private || c.HasEffects() || protect != nil {
		for i := range out {
			if protect != nil && out[i].Kind == "value" {
				out[i].ValueMAC = protect.ObservationMAC(k.Hash, side, i, out[i].Value)
			}
			out[i].Value, out[i].Message = "", ""
		}
	}
	return out
}

// seal hashes what the run means. Values of a masked observation change with
// every run and stay out, as do server messages.
func (r *Report) seal() error {
	type result struct {
		Name, CaseSHA256 string
		Verdict          Verdict
		Reason           string
		Masked           []string
		Source, Target   []Observed
		Difference       *Difference
		Executed         []StatementCount
	}
	var cases []result
	for _, k := range r.Cases {
		v := result{k.Name, k.CaseSHA256, k.Verdict, k.Reason, k.Masked, nil, nil, k.Difference, k.Executed}
		if (k.Verdict == Equal || k.Verdict == EqualUnderApprovedDiff) && len(k.Masked) == 0 {
			for _, list := range []struct{ from, to *[]Observed }{{&k.Source, &v.Source}, {&k.Target, &v.Target}} {
				for _, o := range *list.from {
					o.Message = ""
					*list.to = append(*list.to, o)
				}
			}
		}
		cases = append(cases, v)
	}
	var err error
	r.ResultHash, err = artifact.Hash(struct {
		FormatVersion, CatalogVersion                    int
		PendingStrategies                                []string
		Trigger                                          *TriggerEvidence
		Status, Rules, StableID, Side, ReadonlyApproval  string
		Twin, Sandbox, SourceSHA256, TargetSHA256, Suite string
		Reasons                                          []string
		Cases                                            []result
		Coverage                                         Coverage
		Findings                                         []lint.Finding
		Withheld                                         bool `json:",omitempty"`
	}{r.FormatVersion, r.CatalogVersion, r.PendingStrategies, r.Trigger, r.Status, r.Rules, r.StableID, r.SourceSide, r.ReadonlyApproval, r.Twin, r.Sandbox, r.SourceSHA256, r.TargetSHA256, r.SuiteHash, r.Reasons, cases, r.Coverage, r.Findings, r.Withheld})
	return err
}

// ValidHash checks the semantic result hash before another gate uses it.
// Re-executing the suite gives the approver independent observations.
func (r Report) ValidHash() bool {
	if !r.validObservations() {
		return false
	}
	want := r.ResultHash
	return r.seal() == nil && r.ResultHash == want
}

// Messages and masked values do not enter the result hash. A protected
// report must still reject injected plaintext in those fields.
func (r Report) validObservations() bool {
	digest := func(h string) bool { return len(h) == 64 && strings.Trim(h, "0123456789abcdef") == "" }
	switch r.SourceSide {
	case ProductionReadonly:
		if !r.Withheld || r.Twin != "" || !digest(r.ReadonlyApproval) {
			return false
		}
	case SourceTwin:
		if r.ReadonlyApproval != "" {
			return false
		}
	default:
		return false
	}
	for _, k := range r.Cases {
		if r.Withheld && (k.Difference != nil || k.Verdict == EqualUnderApprovedDiff) {
			return false
		}
		for _, list := range [][]Observed{k.Source, k.Target} {
			for _, o := range list {
				if r.Withheld && (o.Value != "" || o.Message != "" || o.Effects != nil) {
					return false
				}
				if r.SourceSide == ProductionReadonly && o.Kind == "value" {
					if !digest(o.ValueMAC) {
						return false
					}
				} else if o.ValueMAC != "" {
					return false
				}
			}
		}
	}
	return true
}
