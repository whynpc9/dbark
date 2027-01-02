package progbench

import "github.com/whynpc9/dbark/internal/artifact"

// MemberProof is constructed by a trusted adapter, never from a submission.
// A source-only function has definition, dependencies and coverage, but no
// separately compiled target. A target-only function has no source ID.
type MemberProof struct {
	Trial        string `json:"trial"`
	SourceID     string `json:"source_id,omitempty"`
	TargetID     string `json:"target_id,omitempty"`
	Definition   string `json:"source_sha256,omitempty"`
	Translation  string `json:"target_sha256,omitempty"`
	Readback     string `json:"readback_sha256,omitempty"`
	Dependencies string `json:"dependencies_sha256"`
	Coverage     string `json:"coverage_sha256"`
}

func (p MemberProof) matches(trial, sourceID, targetID string, source, target []byte) bool {
	if p.Trial != trial || p.SourceID != sourceID || p.TargetID != targetID || !digest.MatchString(p.Dependencies) || !digest.MatchString(p.Coverage) {
		return false
	}
	if len(source) == 0 && p.Definition != "" || len(source) > 0 && p.Definition != artifact.SHA256(source) {
		return false
	}
	if len(target) == 0 {
		return p.Translation == "" && p.Readback == ""
	}
	return p.Translation == artifact.SHA256(target) && digest.MatchString(p.Readback)
}

// Firing binds the physical readbacks and independent coverage proofs to
// one real DML result. The adapter supplies fresh source and target catalog
// identities and the largest verified single statement count, not a sum.
type Firing struct {
	Trial       string       `json:"trial"`
	Source      Binding      `json:"source"`
	Target      Binding      `json:"target"`
	Settings    string       `json:"settings_sha256"`
	Trigger     MemberProof  `json:"trigger"`
	Function    *MemberProof `json:"trigger_function,omitempty"`
	MaxAffected int64        `json:"max_affected"`
	Suite       string       `json:"test_suite_hash"`
	Result      string       `json:"test_result_hash"`
}

// Seal requires current evidence for both sides in the same trial. Its
// digest is invalidated by a different host, trigger, function, setting,
// dependency, coverage, draft or DML result. This is not an approval.
func (p Firing) Seal(m Manifest, t Task, trial string, source, target Binding, public, draft Files, g Gate) (string, error) {
	if t.Kind != "trigger" || !digest.MatchString(trial) || p.Trial != trial || p.Source != source || p.Target != target ||
		!source.trigger(t.Function != "") || !digest.MatchString(p.Settings) ||
		!g.Tested() || !digest.MatchString(g.ReviewHash) || p.MaxAffected < 2 || p.Result != g.ResultHash || p.Suite != g.SuiteHash || p.Suite != draft.SuiteHash() {
		return "", artifact.ErrInvalid
	}
	needTarget := m.NeedsTargetFunction(t)
	if !target.trigger(needTarget) || len(public["source.sql"]) == 0 || len(draft["target.sql"]) == 0 ||
		!p.Trigger.matches(trial, source.StableID, target.StableID, public["source.sql"], draft["target.sql"]) {
		return "", artifact.ErrInvalid
	}
	src, dst := public["trigger_function/source.sql"], draft["trigger_function/target.sql"]
	if (len(src) > 0) != (t.Function != "") || (len(dst) > 0) != needTarget ||
		(p.Function != nil) != (t.Function != "" || needTarget) || p.Function != nil && !p.Function.matches(trial, source.FunctionID, target.FunctionID, src, dst) {
		return "", artifact.ErrInvalid
	}
	return artifact.Hash(struct {
		Route, Profile, Task, Draft, Review string
		Proof                               Firing
	}{m.Route, m.ProfileID, t.ID, draft.Hash(), g.ReviewHash, p})
}
