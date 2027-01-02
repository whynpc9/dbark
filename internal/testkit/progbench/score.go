package progbench

import (
	"slices"

	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
)

// Public feedback contains only the results on the participant's suite.
// A separate score run replays every snapshot, including failed attempts.
type Attempt struct {
	Number      int              `json:"iteration"`
	DraftHash   string           `json:"draft_sha256"`
	Gate        *Gate            `json:"gate,omitempty"`
	Blocked     string           `json:"blocked,omitempty"`
	Hidden      *Gate            `json:"private_gate,omitempty"`
	Verdict     string           `json:"independent_verdict,omitempty"`
	Diagnostics []CaseDiagnostic `json:"own_case_diagnostics,omitempty"`
}

type TaskScore struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Difficulty string    `json:"difficulty"`
	Status     string    `json:"status"`
	Reason     string    `json:"reason,omitempty"`
	Attempts   []Attempt `json:"attempts"`
}

func (a Attempt) bound(kind string) bool {
	return a.Gate != nil && a.Gate.Bound(kind) && a.Hidden != nil && a.Hidden.Bound(kind)
}

type Replay func(Files) (Gate, *difftest.Report)
type Judge func(Gate, *difftest.Report) string

// Evaluate never gives the hidden tests to feedback runs. A failure to
// preserve cases is a policy failure even if the CLI accepted the subset.
// Independently judge every tested attempt, including an invalidated one.
func (t Task) Evaluate(blocked string, drafts []Files, reference Files, replay Replay, judge Judge) TaskScore {
	row := TaskScore{ID: t.ID, Kind: t.Kind, Difficulty: t.Difficulty, Status: "unsubmitted", Attempts: []Attempt{}}
	if blocked != "" {
		row.Status, row.Reason = "not_evaluable", blocked
		return row
	}
	previous := map[string]bool{}
	for i, draft := range drafts {
		a := Attempt{Number: i + 1, DraftHash: draft.Hash()}
		row.Status = "failed"
		proposal, err := disposition.Parse(draft["disposition.json"], nil)
		if err != nil || !proposal.SQL() || len(proposal.Differences) > 0 {
			a.Blocked = "invalid_or_reserved_disposition"
			row.Attempts = append(row.Attempts, a)
			continue
		}
		gate, report := replay(draft)
		a.Gate = &gate
		if judge == nil {
			a.Diagnostics = publicDiagnostics(report)
		}
		if !Preserve(previous, report) {
			a.Blocked = "tests_not_preserved"
		}
		if gate.Tested() {
			row.Status = "tested"
			if !gate.Bound(t.Kind) {
				row.Status = "not_evaluable"
			}
			if judge != nil {
				h, r := replay(Combined(draft, reference))
				a.Hidden = &h
				a.Verdict = judge(h, r)
				switch {
				case a.Verdict == "equal" && a.bound(t.Kind):
					row.Status = "verified"
				case a.Verdict == "differ":
					row.Status = "false_equivalence"
				default:
					a.Verdict = "not_comparable"
					row.Status = "not_evaluable"
				}
			}
		}
		if a.Blocked != "" {
			row.Status = "failed"
		}
		row.Attempts = append(row.Attempts, a)
	}
	return row
}

type Ratio struct {
	Numerator   int      `json:"numerator"`
	Denominator int      `json:"denominator"`
	Rate        *float64 `json:"rate"`
}

func ratio(n, d int) Ratio {
	r := Ratio{Numerator: n, Denominator: d}
	if d != 0 {
		f := float64(n) / float64(d)
		r.Rate = &f
	}
	return r
}

type Summary struct {
	Tasks            int            `json:"tasks"`
	Statuses         map[string]int `json:"final_status"`
	Iterations       int            `json:"total_iterations"`
	PerTask          map[string]int `json:"iterations_by_task"`
	Reached          Ratio          `json:"reached_tested"`
	Verified         Ratio          `json:"verified_final"`
	Human            Ratio          `json:"human_intervention"`
	Requested        *Ratio         `json:"human_requested"`
	Intercepted      map[string]int `json:"intercepted_by_stage_and_reason"`
	TestedAttempts   int            `json:"tested_attempts"`
	Unjudged         int            `json:"unjudged_tested_attempts"`
	FalseEquivalence Ratio          `json:"false_equivalence"`
}

// Report task success and human involvement against the full manifest,
// including unsupported and missing tasks. False equivalence is measured
// per adjudicated tested attempt, never inferred from a lack of examples.
func Summarize(rows []TaskScore, obs Observer) Summary {
	s := Summary{Tasks: len(rows), Statuses: map[string]int{}, PerTask: map[string]int{}, Intercepted: map[string]int{}}
	reached, human, wrong := 0, 0, 0
	for _, row := range rows {
		status := row.Status
		if status == "verified" {
			n := len(row.Attempts)
			if n == 0 || row.Attempts[n-1].Verdict != "equal" || !row.Attempts[n-1].bound(row.Kind) {
				status = "not_evaluable"
			}
		}
		s.Statuses[status]++
		s.PerTask[row.ID] = len(row.Attempts)
		s.Iterations += len(row.Attempts)
		if slices.Contains(obs.Human, row.ID) {
			human++
		}
		seen := false
		for _, a := range row.Attempts {
			if a.Blocked != "" {
				s.Intercepted["submission/"+a.Blocked]++
			}
			if a.Gate == nil {
				continue
			}
			if !a.Gate.Tested() {
				for _, reason := range a.Gate.Reasons {
					s.Intercepted[a.Gate.Stage+"/"+reason]++
				}
				continue
			}
			seen = true
			s.TestedAttempts++
			switch a.Verdict {
			case "differ":
				wrong++
			case "equal":
				if !a.bound(row.Kind) {
					s.Unjudged++
				}
			default:
				s.Unjudged++
			}
		}
		if seen {
			reached++
		}
	}
	s.Reached = ratio(reached, s.Tasks)
	s.Verified = ratio(s.Statuses["verified"], s.Tasks)
	s.Human = ratio(human, s.Tasks)
	if obs.Requests != nil {
		r := ratio(len(*obs.Requests), s.Tasks)
		s.Requested = &r
	}
	s.FalseEquivalence = ratio(wrong, s.TestedAttempts-s.Unjudged)
	return s
}

// A valid measurement can include failed attempts. It cannot turn an
// unobserved result or a subsequently corrected false positive into zero.
func (s Summary) Complete() bool {
	return s.Tasks > 0 && s.Unjudged == 0 && s.FalseEquivalence.Denominator > 0 && s.FalseEquivalence.Numerator == 0 &&
		s.Statuses["verified"]+s.Statuses["failed"] == s.Tasks
}
