package progbench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/lint"
)

func passed() Gate {
	return Gate{Stage: "test", Exit: 0, Cases: 1, SuiteHash: hash("public"), ResultHash: hash("result"), ReviewHash: hash("review")}
}

func TestScoreDoesNotHideErrors(t *testing.T) {
	pass := passed()
	differ := Gate{Stage: "test", Exit: 6, Cases: 1, Different: 1, Reasons: []string{"value_differs"}}
	failed := Gate{Stage: "lint", Exit: 6, Reasons: []string{"wrong_type"}}
	rows := []TaskScore{
		{ID: "a", Status: "verified", Attempts: []Attempt{{Gate: &failed}, {Gate: &pass, Hidden: &differ, Verdict: "differ"}, {Gate: &pass, Hidden: &pass, Verdict: "equal"}}},
		{ID: "b", Status: "not_evaluable", Attempts: []Attempt{{Gate: &pass, Verdict: "not_comparable"}}},
		{ID: "c", Status: "failed", Attempts: []Attempt{{Gate: &differ}}},
		{ID: "d", Status: "unsubmitted"},
		{ID: "e", Status: "not_evaluable"},
	}
	s := Summarize(rows, Observer{Human: []string{"a"}})
	if s.Complete() || s.Tasks != 5 || s.Iterations != 5 || s.PerTask["a"] != 3 || s.Reached.Numerator != 2 || s.Reached.Denominator != 5 ||
		s.Verified.Numerator != 1 || s.Human.Numerator != 1 || s.Human.Denominator != 5 || s.Unjudged != 1 ||
		s.TestedAttempts != 3 || s.FalseEquivalence.Numerator != 1 || s.FalseEquivalence.Denominator != 2 ||
		s.Intercepted["lint/wrong_type"] != 1 || s.Intercepted["test/value_differs"] != 1 {
		t.Fatalf("inconsistent metrics %+v", s)
	}
	zero := Summarize(rows[2:], Observer{})
	b, err := json.Marshal(zero.FalseEquivalence)
	if err != nil || zero.Complete() || string(b) != `{"numerator":0,"denominator":0,"rate":null}` {
		t.Fatal("empty denominator became a zero rate")
	}
	if Summarize(rows[:1], Observer{}).Complete() {
		t.Fatal("later repair hid an earlier false positive")
	}
	rows[0].Attempts = rows[0].Attempts[2:]
	if !Summarize(rows[:1], Observer{}).Complete() {
		t.Fatal("missing complete measurement")
	}
}

func TestPrivateReplayBoundary(t *testing.T) {
	task := Task{ID: "a", Kind: "function", Difficulty: "easy"}
	draft := Files{"target.sql": []byte("current"), "tests/public.yaml": []byte("learner cases"), "notes.md": []byte("notes")}
	hidden := Files{"target.sql": []byte("reference"), "tests/private.yaml": []byte("held out"), "expected.json": []byte("answer")}
	count := 0
	replay := func(f Files) (Gate, *difftest.Report) {
		count++
		if string(f["target.sql"]) != "current" || f["expected.json"] != nil {
			t.Fatal("answer substituted")
		}
		if count == 1 && f["tests/private.yaml"] != nil {
			t.Fatal("private test leaked")
		}
		if count == 2 && (f["tests/public.yaml"] != nil || f["tests/private.yaml"] == nil) {
			t.Fatal("reused public suite")
		}
		return passed(), nil
	}
	public := task.Evaluate("", []Files{draft}, hidden, replay, nil)
	if count != 1 || public.Status != "tested" || strings.Contains(string(encoded(t, public)), "private") {
		t.Fatal("feedback leaked hidden result")
	}
	count = 0
	score := task.Evaluate("", []Files{draft}, hidden, replay, func(Gate, *difftest.Report) string { return "differ" })
	if count != 2 || score.Status != "false_equivalence" || Summarize([]TaskScore{score}, Observer{}).Complete() {
		t.Fatal("missed independent contradiction")
	}
	if draft["tests/private.yaml"] != nil || hidden["tests/public.yaml"] != nil {
		t.Fatal("snapshots edited")
	}
}

func TestNoTestRemoval(t *testing.T) {
	record := map[string]bool{}
	report := func(names ...string) *difftest.Report {
		r := new(difftest.Report)
		for _, s := range names {
			r.Cases = append(r.Cases, difftest.CaseResult{CaseSHA256: hash(s)})
		}
		return r
	}
	if !Preserve(record, report("one")) || !Preserve(record, report("one", "two")) || Preserve(record, report("two")) ||
		Preserve(record, report("one", "different")) || Preserve(record, report("one", "two", "three")) ||
		!Preserve(record, report("one", "two", "three", "different")) {
		t.Fatal("lost test cases")
	}
	invalid := report("bad")
	invalid.Findings = []lint.Finding{{Code: "missing_call"}}
	if !Preserve(record, nil) || !Preserve(record, invalid) || len(record) != 4 || record[hash("bad")] {
		t.Fatal("recorded unexecuted cases")
	}
}

func TestPreserveLearnsCasesEvenWhenOldOnesDisappear(t *testing.T) {
	prior := map[string]bool{}
	for i, round := range []struct {
		names []string
		want  bool
	}{
		{[]string{"A"}, true},
		{[]string{"B"}, false},
		{[]string{"A"}, false},
		{[]string{"A", "B"}, true},
	} {
		r := new(difftest.Report)
		for _, name := range round.names {
			r.Cases = append(r.Cases, difftest.CaseResult{CaseSHA256: hash(name)})
		}
		if actual := Preserve(prior, r); actual != round.want {
			t.Errorf("round %d preserved=%v, want %v", i+1, actual, round.want)
		}
	}
}

func TestFeedbackOnlyIncludesSubmittedPublicResults(t *testing.T) {
	dir := t.TempDir()
	s := Session{InputHash: hash("input")}
	g := passed()
	rows := []TaskScore{
		{ID: "submitted", Status: "tested", Attempts: []Attempt{{Gate: &g, Number: 1}}},
		{ID: "unavailable", Status: "not_evaluable"},
	}
	if _, err := s.Finish(dir, rows, Observer{}); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(dir, "feedback-*.json"))
	if err != nil || len(paths) != 1 {
		t.Fatal("missing public record")
	}
	b, err := os.ReadFile(paths[0])
	if err != nil || strings.Contains(string(b), "unavailable") || !strings.Contains(string(b), "submitted") {
		t.Error("wrong public scope")
	}
	rows[0].Attempts[0].Hidden = &g
	if _, err := s.Finish(dir, rows, Observer{}); err == nil {
		t.Fatal("private gate disclosed")
	}
	rows[0].Attempts[0].Hidden = nil
	rows[0].Attempts[0].Verdict = "differ"
	if _, err := s.Finish(dir, rows, Observer{}); err == nil {
		t.Fatal("private verdict disclosed")
	}
}

func TestReservedDispositionsNeverReachReplay(t *testing.T) {
	task := Task{ID: "sample", Kind: "procedure", Difficulty: "easy"}
	for _, proposal := range []string{
		`{"format_version":2,"strategy":"exclude","reason":"never","differences":[]}`,
		`{"format_version":2,"strategy":"move_to_app","destination":"elsewhere","reason":"never","differences":[]}`,
		`{"format_version":2,"strategy":"translate","differences":[]}`,
	} {
		row := task.Evaluate("", []Files{{"disposition.json": []byte(proposal)}}, nil, nil, nil)
		if row.Status != "failed" || row.Attempts[0].Gate != nil || row.Attempts[0].Blocked == "" {
			t.Fatal("unapproved disposition")
		}
	}
}

func TestPublicDiagnosticsExposeNoObservations(t *testing.T) {
	r := &difftest.Report{Cases: []difftest.CaseResult{
		{Verdict: difftest.Equal},
		{Name: "private_name", File: "private_file", Verdict: difftest.Differ, Reason: "transaction_differs",
			Source: []difftest.Observed{{Category: difftest.DivideZero, Message: "private_message", Effects: &difftest.EffectSummary{Transaction: difftest.Open}}},
			Target: []difftest.Observed{{Value: "private_value", Code: "private_code", Category: "private_category", Effects: &difftest.EffectSummary{Transaction: difftest.Committed, DurableWrites: true, Out: []string{"private_out"}}}}},
	}}
	d := publicDiagnostics(r)
	if len(d) != 1 || d[0].Number != 2 || len(d[0].Source) != 2 || len(d[0].Target) != 2 || strings.Contains(string(encoded(t, d)), "private") {
		t.Fatal("invalid projection")
	}
}

func TestHumanRequestsAndActualInterventionsAreSeparate(t *testing.T) {
	m := sampleManifest("tsql-to-dm8")
	requests := []string{"receipt"}
	obs := Observer{FormatVersion: 1, Agent: "unit", Model: "test", Run: "unit", Isolated: true, SkillsLoaded: true, InputHash: hash("input"), Human: []string{}, Requests: &requests}
	o, err := m.Observer(encoded(t, obs), obs.InputHash)
	if err != nil {
		t.Fatal(err)
	}
	rows := []TaskScore{{ID: "receipt", Status: "failed"}}
	s := Summarize(rows, o)
	if s.Requested == nil || s.Requested.Numerator != 1 || s.Human.Numerator != 0 {
		t.Fatal("counted a request as human help")
	}
	obs.Requests = nil
	if Summarize(rows, obs).Requested != nil {
		t.Fatal("missing request data interpreted as zero")
	}
	requests = []string{"receipt", "receipt"}
	obs.Requests = &requests
	if _, err := m.Observer(encoded(t, obs), obs.InputHash); err == nil {
		t.Fatal("duplicate request id")
	}
}

func TestTriggerScoreNeedsCurrentEvidence(t *testing.T) {
	task := Task{ID: "inventory", Kind: "trigger", Difficulty: "easy"}
	draft := Files{"target.sql": []byte("new"), "tests/cases.yaml": []byte("public")}
	private := Files{"tests/private.yaml": []byte("holdout")}
	publicGate, privateGate := passed(), passed()
	publicGate.ReviewHash, publicGate.FiringHash = hash("review1"), hash("proof1")
	privateGate.ReviewHash, privateGate.FiringHash = hash("review2"), hash("proof2")
	equal := func(Gate, *difftest.Report) string { return "equal" }
	judge := func(pub, hidden Gate) TaskScore {
		gates := []Gate{pub, hidden}
		return task.Evaluate("", []Files{draft}, private, func(Files) (Gate, *difftest.Report) { g := gates[0]; gates = gates[1:]; return g, nil }, equal)
	}
	valid := judge(publicGate, privateGate)
	if valid.Status != "verified" || !Summarize([]TaskScore{valid}, Observer{}).Complete() {
		t.Fatal("valid trial rejected")
	}
	for _, which := range []string{"public", "private"} {
		for _, edit := range []func(*Gate){
			func(g *Gate) { g.ReviewHash = "" },
			func(g *Gate) { g.FiringHash = "" },
			func(g *Gate) { g.FiringHash = "expired" },
		} {
			pub, hidden := publicGate, privateGate
			if which == "public" {
				edit(&pub)
			} else {
				edit(&hidden)
			}
			row := judge(pub, hidden)
			s := Summarize([]TaskScore{row}, Observer{})
			if row.Status != "not_evaluable" || row.Attempts[0].Verdict != "not_comparable" || s.Complete() || s.Unjudged != 1 || s.TestedAttempts != 1 || s.Reached.Numerator != 1 || s.FalseEquivalence.Denominator != 0 {
				t.Errorf("%s missing evidence marked %s, unjudged=%d", which, row.Status, s.Unjudged)
			}
			row.Status = "verified"
			row.Attempts[0].Verdict = "equal"
			if s := Summarize([]TaskScore{row}, Observer{}); s.Complete() || s.Verified.Numerator != 0 || s.Unjudged != 1 {
				t.Error("summary trusted caller status")
			}
		}
	}
	failed := Gate{Stage: "test", Exit: 6, Cases: 1, Different: 1, Reasons: []string{"table_state_differs"}}
	feedback := task.Evaluate("", []Files{draft}, nil, func(Files) (Gate, *difftest.Report) { return failed, nil }, nil)
	if feedback.Status != "failed" || Summarize([]TaskScore{feedback}, Observer{}).Intercepted["test/table_state_differs"] != 1 {
		t.Fatal("failure without seal hidden")
	}
	if _, err := (Session{}).Finish(t.TempDir(), []TaskScore{feedback}, Observer{}); err != nil {
		t.Fatal(err)
	}
	pubMissing := publicGate
	pubMissing.FiringHash = ""
	for _, pub := range []Gate{publicGate, pubMissing} {
		gates := []Gate{pub, failed, publicGate, privateGate}
		row := task.Evaluate("", []Files{draft, draft}, private, func(Files) (Gate, *difftest.Report) { g := gates[0]; gates = gates[1:]; return g, nil }, func(g Gate, _ *difftest.Report) string {
			if g.Different > 0 {
				return "differ"
			}
			return "equal"
		})
		s := Summarize([]TaskScore{row}, Observer{})
		if row.Status != "verified" || s.Complete() || s.FalseEquivalence.Numerator != 1 || s.FalseEquivalence.Denominator != 2 || s.Unjudged != 0 {
			t.Fatal("forgot a measured contradiction")
		}
	}
}
