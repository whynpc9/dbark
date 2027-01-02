package difftest

import (
	"context"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/lint"
)

// DiagnosisVersion covers results/diagnosis_*.json.
const DiagnosisVersion = 3

// The sides that can run alone.
const (
	SourceOnly = "source"
	TargetOnly = "target"
)

// SingleSide is the coverage basis of a diagnosis. The same declarations as in
// a full test, but nobody compared what the cases did.
const SingleSide = "declared_single_side"

// Diagnosed is what one side did with one case. It is no verdict.
type Diagnosed struct {
	Name       string `json:"name"`
	File       string `json:"file"`
	CaseSHA256 string `json:"case_sha256"`
	// Outcome is value, null or error, the same in every execution. It is
	// empty if the case proved nothing, and Reason says why.
	Outcome  string     `json:"outcome,omitempty"`
	Category string     `json:"category,omitempty"`
	Reason   string     `json:"reason,omitempty"`
	Covers   []string   `json:"covers"`
	Observed []Observed `json:"observed"`
}

// Diagnosis is a type of its own, without a pass and without a result hash,
// so that nothing can take it for the evidence of a test.
type Diagnosis struct {
	FormatVersion    int            `json:"format_version"`
	Kind             string         `json:"kind"`   // single_side_diagnosis
	Status           string         `json:"status"` // diagnosed or diagnosis_incomplete
	Rules            string         `json:"rules"`
	StableID         string         `json:"stable_id"`
	Side             string         `json:"side"`
	SourceSide       string         `json:"source_side,omitempty"`
	ReadonlyApproval string         `json:"readonly_approval_hash,omitempty"`
	Twin             string         `json:"twin_registration_hash,omitempty"`
	Sandbox          string         `json:"sandbox_registration_hash,omitempty"`
	SourceSHA256     string         `json:"source_sha256"`
	TargetSHA256     string         `json:"target_sha256,omitempty"`
	SuiteHash        string         `json:"test_suite_hash"`
	Withheld         bool           `json:"values_withheld,omitempty"`
	Cases            []Diagnosed    `json:"cases"`
	Coverage         Coverage       `json:"coverage"`
	Findings         []lint.Finding `json:"findings"`
}

// Complete says that the side could run every case, not that it was right.
func (d Diagnosis) Complete() bool { return d.Status == "diagnosed" }

// Diagnose runs the suite on one side with the checks, the repeats and the
// rollback of a full test. Accepted waivers belong to a verdict, so they have
// no say here.
func (c *Contract) Diagnose(ctx context.Context, s Suite, name string, side Side) (Diagnosis, error) {
	d := Diagnosis{FormatVersion: DiagnosisVersion, Kind: "single_side_diagnosis", Status: "diagnosis_incomplete", Rules: Rules, StableID: c.StableID, Side: name,
		SourceSHA256: c.Outline.SourceSHA256, SuiteHash: s.Hash, Withheld: c.Private, Cases: []Diagnosed{}, Findings: s.Findings, Coverage: c.coverage(s.Cases, nil)}
	d.Coverage.Basis = SingleSide
	protect, _ := side.(protectedSource)
	if protect != nil && (name != SourceOnly || c.Procedure != nil || len(c.Tables) != 0 || protect.ReadonlyApprovalHash() == "") {
		return Diagnosis{}, artifact.ErrInvalid
	}
	if name == SourceOnly {
		d.SourceSide, d.Twin = SourceTwin, c.Twin
		if protect != nil {
			d.SourceSide, d.ReadonlyApproval, d.Twin, d.Withheld = ProductionReadonly, protect.ReadonlyApprovalHash(), "", true
		}
	} else {
		d.Sandbox, d.TargetSHA256 = c.Sandbox, c.TargetSHA256
	}
	if len(s.Findings) > 0 {
		return d, nil
	}
	if err := side.Begin(ctx); err != nil {
		return d, err
	}
	stopped, complete := false, len(s.Cases) > 0
	for _, k := range s.Cases {
		var list []Outcome
		for i := 0; i < Repetitions && !stopped; i++ {
			o, err := side.Run(ctx, Call{k.Arguments, k.Omitted, k.Rows})
			if err != nil {
				return d, err
			}
			list = append(list, o)
			stopped = first(list) != nil // the session of a runaway function is gone
		}
		v := Diagnosed{Name: k.Name, File: k.File, CaseSHA256: k.Hash, Covers: k.Covers, Observed: c.observed(k, list, protect, name)}
		if v.Reason = c.alone(k, name, list); v.Reason == "" {
			v.Outcome, v.Category = v.Observed[0].Kind, v.Observed[0].Category
		}
		complete = complete && v.Reason == ""
		d.Cases = append(d.Cases, v)
	}
	if err := side.End(ctx); err != nil {
		return d, err
	}
	if complete {
		d.Status = "diagnosed"
	}
	return d, nil
}

// alone says why the executions of one side show no stable observation. Only
// what this side can tell by itself is checked.
func (c *Contract) alone(k Case, name string, list []Outcome) string {
	if first(list) != nil {
		return name + "_timeout"
	}
	if reason := c.unusable(k, name, list); reason != "" {
		return reason
	}
	if c.Procedure != nil {
		return c.procedureAlone(k, name, list)
	}
	all := results(list)
	for _, r := range all {
		switch {
		case r.Invalid || r.Failure == nil && !c.Returns.holds(r.Value):
			return name + "_value_outside_contract"
		case r.Failure != nil && r.Failure.Category == Permission:
			return name + "_permission"
		}
	}
	declared := k.Masked[Return] != ""
	moving := c.changing(list) || name == SourceOnly && c.clock(k) || name == TargetOnly && c.targetClock(k)
	switch {
	case moving && !declared:
		return "undeclared_nondeterminism"
	case declared && !moving && name == SourceOnly:
		return "nondeterminism_not_in_source"
	}
	for _, r := range all {
		if (r.Failure == nil) != (all[0].Failure == nil) || (r.Value == nil) != (all[0].Value == nil) {
			if name == TargetOnly && !c.changing(list) {
				return "target_depends_on_call_context"
			}
			return "unstable"
		}
	}
	if f := all[0].Failure; f != nil {
		if !k.Observe[Error] {
			return "error_not_observed"
		}
		if k.Message != "" && slices.ContainsFunc(all, func(r Result) bool { return !strings.Contains(r.Failure.Message, k.Message) }) {
			return "error_message_differs"
		}
		return ""
	}
	if !k.Observe[Return] {
		return "return_not_observed"
	}
	if !declared && slices.ContainsFunc(list[0].Results, func(r Result) bool { return !c.alike(r, all[0]) }) {
		return "target_depends_on_call_context"
	}
	return ""
}
