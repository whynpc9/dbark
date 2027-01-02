package review

import (
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/lint"
)

func TestReviewDerivesCountsAndCoversFromBoundFields(t *testing.T) {
	r := difftest.Report{
		Counts: map[string]int{"equal": 10},
		Cases: []difftest.CaseResult{
			{Name: "one", Verdict: difftest.Equal, Covers: []string{"uncovered"}},
			{Name: "two", Verdict: difftest.Differ},
		},
		Coverage: difftest.Coverage{Branches: []difftest.BranchCoverage{
			{ID: "taken", Cases: []string{"one"}},
			{ID: "uncovered"},
		}},
	}
	s := SummarizeTest(r)
	if s.Counts[string(difftest.Equal)] != 1 || s.Counts[string(difftest.Differ)] != 1 ||
		!slices.Equal(s.Cases[0].Covers, []string{"taken"}) || len(s.Cases[1].Covers) != 0 {
		t.Fatal("a redundant report field changed the review")
	}
}

func TestReviewOnlyCarriesTestDecisions(t *testing.T) {
	const marker = "private-observation"
	obs := []difftest.Observed{{Value: marker, Message: marker}}
	d := Document{Test: SummarizeTest(difftest.Report{
		SourceSide: difftest.SourceTwin, ResultHash: "result-digest",
		Cases:    []difftest.CaseResult{{Name: "keep-name", Source: obs, Target: obs, Reason: marker}},
		Findings: []lint.Finding{{Code: "keep-code", Hint: marker, Name: marker}},
	})}
	js, md, err := d.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{string(js), string(md)} {
		if strings.Contains(b, marker) {
			t.Fatal("private observations leaked")
		}
		for _, want := range []string{difftest.SourceTwin, "keep-name", "keep-code", "result-digest"} {
			if !strings.Contains(b, want) {
				t.Fatal("incomplete test summary")
			}
		}
	}
}
