package workspace

import (
	"slices"
	"time"
)

type State string

// The order of the first eight states is the order of the gates.
const (
	Pending             State = "pending"
	Drafting            State = "drafting"
	LintOK              State = "lint_ok"
	Compiled            State = "compiled"
	Tested              State = "tested"
	Approved            State = "approved"
	Deployed            State = "deployed"
	VerifiedAfterDeploy State = "verified_after_deploy"

	Blocked    State = "blocked"
	NeedsHuman State = "needs_human"
	Excluded   State = "excluded"
)

// SourceChanged and PlanChanged are reasons of a workspace that init has to refresh.
const (
	SourceChanged = "source_changed"
	PlanChanged   = "plan_changed"
)

// NeedsInitReason reports whether a pending reason requires running workspace init.
func NeedsInitReason(reason string) bool {
	return reason == SourceChanged || reason == PlanChanged
}

// Inputs are digests of everything a stage depends on. A missing one is the
// empty string and only equals another missing one.
type Inputs map[string]string

const (
	InVerificationMode = "verification_mode"
	InResult           = "test_result"
	InCatalog          = "catalog_version"
	InApprovalRules    = "approval_rules"
	InApproval         = "approval"

	InSource       = "source"
	InOutline      = "outline"
	InContext      = "context"
	InTarget       = "target"
	InDisposition  = "disposition"
	InProfile      = "profile"
	InLintRules    = "lint_rules"
	InSandbox      = "sandbox"      // the registered sandbox and its isolation proof
	InObject       = "object"       // the physical object left by compile
	InDependencies = "dependencies" // the physical objects it was compiled against

	InTests            = "tests" // every file below tests/
	InTestRules        = "test_rules"
	InTestDependencies = "test_dependencies" // every routine and table that a test can reach
	InTwin             = "twin"              // the registered source twin
	InSourceSide       = "source_side"
	InReadonlyApproval = "readonly_approval_hash" // one signed decision, only for the production route
	InWaivers          = "waivers"                // what a person accepted without a passing case
	InConsents         = "consents"               // individual operator approvals
)

// Stage is one gate. Its evidence counts only while every input is unchanged
// and all earlier stages still pass.
type Stage struct {
	Name   string
	State  State
	Inputs []string
}

var (
	lintInputs       = []string{InSource, InOutline, InContext, InTarget, InDisposition, InProfile, InLintRules}
	compileInputs    = append(slices.Clone(lintInputs), InSandbox, InObject, InDependencies)
	testInputs       = append(slices.Clone(compileInputs), InTests, InTestRules, InTwin, InWaivers, InConsents, InTestDependencies, InSourceSide, InReadonlyApproval)
	approvalInputs   = append(slices.Clone(testInputs), InResult, InCatalog, InApprovalRules, InVerificationMode)
	deploymentInputs = append(slices.Clone(approvalInputs), InApproval)
)

// Stages is ordered. A new gate appends its entry and its input names.
var Stages = []Stage{
	{"lint", LintOK, lintInputs},
	{"compile", Compiled, compileInputs},
	{"test", Tested, testInputs},
	{"approve", Approved, approvalInputs},
	{"deploy", Deployed, deploymentInputs},
	{"verify", VerifiedAfterDeploy, deploymentInputs},
}

// Evidence is the recorded outcome of one stage.
type Evidence struct {
	Passed bool      `json:"passed"`
	Inputs Inputs    `json:"inputs"`
	Result string    `json:"result_file"`
	At     time.Time `json:"at"`
}

// rank is the number of gates that a state has passed.
func rank(s State) int {
	return slices.IndexFunc(Stages, func(x Stage) bool { return x.State == s }) + 1
}

// Reached reports whether a state has passed the gate that leads to another.
func (s State) Reached(gate State) bool { return rank(gate) > 0 && rank(s) >= rank(gate) }

// NextGate is the gate that an agent has to pass next. There is none once
// only a person can continue: approval and everything behind it.
func (s State) NextGate() (Stage, bool) {
	n := rank(s)
	if n == len(Stages) || slices.Contains([]State{Approved, Deployed, VerifiedAfterDeploy}, Stages[n].State) {
		return Stage{}, false
	}
	return Stages[n], true
}

func stage(name string) Stage {
	return Stages[slices.IndexFunc(Stages, func(s Stage) bool { return s.Name == name })]
}

func (s Stage) bind(current Inputs) Inputs {
	out := Inputs{}
	for _, key := range s.Inputs {
		out[key] = current[key]
	}
	return out
}

// Matches compares only inputs that this gate uses. Earlier reports may
// have been written before tests or a sandbox even existed.
func Matches(name string, recorded, current Inputs) bool {
	s := stage(name)
	return s.changed(Evidence{Inputs: s.bind(recorded)}, current) == ""
}

// StageInputs omits unrelated fields from an earlier stage's review.
// In particular, lint and compile have no source execution side.
func StageInputs(name string, current Inputs) Inputs { return stage(name).bind(current) }

// ApprovalInputs is the complete ordered gate projection. Inputs added to
// the earlier stages are also bound by the signature.
func ApprovalInputs(current Inputs) Inputs { return StageInputs("approve", current) }

// changed names the first input that differs, or is empty.
func (s Stage) changed(e Evidence, current Inputs) string {
	for _, key := range s.Inputs {
		if got, ok := e.Inputs[key]; !ok || got != current[key] {
			return key
		}
	}
	return ""
}

// derive computes the state from evidence and current inputs. Nothing can
// assert a state directly.
func derive(evidence map[string]Evidence, current Inputs) (State, string) {
	if e, ok := evidence["approve"]; ok {
		if key := stage("approve").changed(e, current); key != "" {
			return Drafting, key + "_changed"
		}
	}
	if current[InTarget] == "" {
		return Pending, "no_target"
	}
	state, reason := Drafting, "lint_not_run"
	for i, s := range Stages {
		e, ok := evidence[s.Name]
		// An explicitly approved untested release has no test stage. Never
		// synthesize passing test evidence or skip a failed or stale run.
		if s.Name == "test" && current[InVerificationMode] == "compiled_only" {
			if ok || !evidence["approve"].Passed || current[InConsents] == "" ||
				current[InTests] != "" || current[InResult] != "" || current[InReadonlyApproval] != "" {
				return state, "compiled_only_invalid"
			}
			continue
		}
		if !ok {
			if state.Reached(Tested) {
				return state, ""
			}
			return state, s.Name + "_not_run"
		}
		if key := s.changed(e, current); key != "" {
			return state, key + "_changed"
		}
		if !e.Passed {
			return state, s.Name + "_failed"
		}
		if state, reason = s.State, ""; i+1 < len(Stages) {
			reason = Stages[i+1].Name + "_not_run"
		}
	}
	return state, reason
}
