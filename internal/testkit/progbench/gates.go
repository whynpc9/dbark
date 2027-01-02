package progbench

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// Gate is safe for publication. Do not pass through filenames, case names,
// SQL, observation values, server messages, hints or participant-supplied text.
type Gate struct {
	Stage        string    `json:"stage"`
	Exit         int       `json:"exit"`
	Reasons      []string  `json:"reasons,omitempty"`
	Findings     []Finding `json:"findings,omitempty"`
	Cases        int       `json:"cases,omitempty"`
	Different    int       `json:"different,omitempty"`
	Incomparable int       `json:"not_comparable,omitempty"`
	SuiteHash    string    `json:"test_suite_hash,omitempty"`
	ResultHash   string    `json:"test_result_hash,omitempty"`
	ReviewHash   string    `json:"review_hash,omitempty"`
	FiringHash   string    `json:"firing_sha256,omitempty"`
}

type Finding struct {
	Code   string `json:"code"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

var code = regexp.MustCompile("^([a-z][a-z0-9_]{0,79}|server_error_-[0-9]{1,10})$")

func (g Gate) Tested() bool {
	return g.Stage == "test" && g.Exit == 0 && g.Cases > 0 && g.Different == 0 && g.Incomparable == 0 &&
		len(g.Reasons) == 0 && digest.MatchString(g.SuiteHash) && digest.MatchString(g.ResultHash)
}

// Bound is checked after the CLI passes and the adapter obtains a fresh
// review. Tested must stay independent: Seal itself relies on Tested.
func (g Gate) Bound(kind string) bool {
	return g.Tested() && digest.MatchString(g.ReviewHash) &&
		(kind != "trigger" || digest.MatchString(g.FiringHash))
}

// Input comes from the trusted catalog and the exact snapshot installed
// for this replay. The suite digest follows workspace.Tests.
type Input struct {
	StableID, Kind, SourceHash string
	Draft                      Files
}

func (f Files) SuiteHash() string {
	var names []string
	for name, b := range f {
		if testFile.MatchString(name) {
			names = append(names, name+":"+artifact.SHA256(b))
		}
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	h, _ := artifact.Hash(names)
	return h
}

// Inspect uses the real CLI exit status and rechecks its freshly written
// report. Inputs from the participant never supply a verdict or evidence.
func (in Input) Inspect(step string, exit int, stdout string, raw []byte) (Gate, *difftest.Report, error) {
	var line struct {
		Status, State string
		StableID      string `json:"stable_id"`
		Findings      []Finding
		Suite         string `json:"test_suite_hash"`
		Result        string `json:"test_result_hash"`
		Side          string `json:"source_side"`
		Basis         string `json:"coverage_basis"`
		Coverage      string
		Cases         []struct{ Verdict, Reason string }
		Conditions    *disposition.Conditions `json:"release_conditions,omitempty"`
		Pending       []string                `json:"pending_testing_strategies,omitempty"`
	}
	want := map[string]string{"lint": "lint_ok", "compile": "compiled", "test": "tested"}[step]
	if exit == 6 && want != "" {
		want = step + "_failed"
	}
	invalid := func() (Gate, *difftest.Report, error) { return Gate{}, nil, artifact.ErrInvalid }
	if exit != 0 && exit != 6 || json.Unmarshal([]byte(stdout), &line) != nil ||
		line.StableID != in.StableID || want == "" || line.Status != want {
		return invalid()
	}
	g := Gate{Stage: step, Exit: exit, Findings: line.Findings}
	for _, f := range line.Findings {
		g.Reasons = append(g.Reasons, f.Code)
	}
	var report *difftest.Report
	if step == "test" {
		r := new(difftest.Report)
		if artifact.Decode(raw, r) != nil || !r.ValidHash() || r.FormatVersion != difftest.ReportVersion ||
			r.StableID != in.StableID || r.SourceSide != difftest.SourceTwin || r.SourceSide != line.Side ||
			r.CatalogVersion != disposition.CatalogVersion || r.Rules != difftest.Rules || r.ReadonlyApproval != "" ||
			r.SourceSHA256 != in.SourceHash || r.SourceSHA256 != r.Coverage.SourceSHA256 || r.SuiteHash != in.Draft.SuiteHash() ||
			r.TargetSHA256 != artifact.SHA256(in.Draft["target.sql"]) || r.Status != line.Status || r.Withheld ||
			r.Inputs[workspace.InTarget] != r.TargetSHA256 || r.Inputs[workspace.InSource] != r.SourceSHA256 ||
			r.Inputs[workspace.InTests] != r.SuiteHash || r.Inputs[workspace.InWaivers] != "" || r.Inputs[workspace.InConsents] != "" ||
			!digest.MatchString(r.Twin) || !digest.MatchString(r.Sandbox) || r.Twin != r.Inputs[workspace.InTwin] || r.Sandbox != r.Inputs[workspace.InSandbox] ||
			r.SuiteHash != line.Suite || r.ResultHash != line.Result || !digest.MatchString(r.ResultHash) ||
			r.Coverage.Basis != difftest.Declared || r.Coverage.Basis != line.Basis || r.Coverage.Status != line.Coverage ||
			len(r.Cases) != len(line.Cases) || (line.State == "tested") != (exit == 0) {
			return invalid()
		}
		g.Cases, g.SuiteHash, g.ResultHash = len(r.Cases), r.SuiteHash, r.ResultHash
		g.Reasons = append(g.Reasons, r.Reasons...)
		for i, c := range r.Cases {
			// A rejected case can carry a measured difference. An approval
			// or a masked observation has no place on this benchmark route.
			if string(c.Verdict) != line.Cases[i].Verdict || c.Reason != line.Cases[i].Reason || len(c.Masked) > 0 ||
				c.Difference != nil && (c.Verdict != difftest.Differ || c.Difference.Approval != "") {
				return invalid()
			}
			switch c.Verdict {
			case difftest.Differ:
				g.Different++
			case difftest.NotComparable:
				g.Incomparable++
			case difftest.Equal:
			default:
				return invalid()
			}
			if c.Reason != "" {
				g.Reasons = append(g.Reasons, c.Reason)
			}
		}
		cond := line.Conditions
		if exit == 0 && (!g.Tested() || !r.Verifiable() || line.Coverage != "complete" ||
			len(r.PendingStrategies) > 0 || len(line.Pending) > 0 ||
			cond == nil && (in.Kind != "function" || len(in.Draft["disposition.json"]) != 0) ||
			cond != nil && (!cond.Valid() || cond.Mode != disposition.Tested || len(cond.Decisions) != 0)) {
			return invalid()
		}
		report = r
	}
	if exit == 0 && len(g.Reasons) > 0 || exit != 0 && len(g.Reasons) == 0 {
		return invalid()
	}
	for _, reason := range g.Reasons {
		if !code.MatchString(reason) {
			return invalid()
		}
	}
	slices.Sort(g.Reasons)
	g.Reasons = slices.Compact(g.Reasons)
	return g, report, nil
}

type expected struct {
	Kind     string `json:"kind"`
	Value    string `json:"value,omitempty"`
	Category string `json:"category,omitempty"`
}

// Oracle compares every physical call, not only the CLI's equal tag. For
// DM8 scalar functions the target is called in two forms on each repetition.
// A bad reference or a changed source invalidates the measurement.
func Oracle(g Gate, r *difftest.Report, expectedJSON []byte) string {
	if g.Stage != "test" || r == nil || len(r.Cases) == 0 {
		return "not_comparable"
	}
	var want map[string]expected
	if artifact.Decode(expectedJSON, &want) != nil || len(want) != len(r.Cases) {
		return "not_comparable"
	}
	different := false
	for _, c := range r.Cases {
		e := want[c.Name]
		delete(want, c.Name)
		if e.Kind != "null" && e.Kind != "value" && e.Kind != "error" || e.Kind == "error" && e.Category == "" ||
			len(c.Source) != difftest.Repetitions || len(c.Target) != 2*difftest.Repetitions {
			return "not_comparable"
		}
		for _, o := range c.Source {
			if e != (expected{o.Kind, o.Value, o.Category}) {
				return "not_comparable"
			}
		}
		for _, o := range c.Target {
			if !slices.Contains([]string{"value", "null", "error"}, o.Kind) {
				return "not_comparable"
			}
			if e != (expected{o.Kind, o.Value, o.Category}) {
				different = true
			}
		}
	}
	if different || g.Different != 0 {
		return "differ"
	}
	if !g.Tested() || g.Incomparable > 0 || len(want) != 0 {
		return "not_comparable"
	}
	return "equal"
}

// Preserve every case once it has reached the comparison engine. A new YAML
// file may add cases. A parser rejection can still be fixed and resubmitted.
func Preserve(prior map[string]bool, r *difftest.Report) bool {
	if r == nil || len(r.Findings) != 0 {
		return true
	}
	next := map[string]bool{}
	for _, c := range r.Cases {
		next[c.CaseSHA256] = true
	}
	complete := true
	for h := range prior {
		if !next[h] {
			complete = false
			break
		}
	}
	// A rejected round still reached comparison. Those cases become
	// mandatory too, even when a later round restores older ones.
	maps.Copy(prior, next)
	return complete
}

// Combined keeps the participant's exact SQL and disposition. Only the
// suite is replaced, in a new in-memory snapshot for the private replay.
func Combined(draft, reference Files) Files {
	out := Files{}
	for name, b := range draft {
		if !strings.HasPrefix(name, "tests/") {
			out[name] = b
		}
	}
	for name, b := range reference {
		if testFile.MatchString(name) {
			out[name] = b
		}
	}
	return out
}
