package review

import (
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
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

func TestReadonlyDecisionVisibleInBothReviews(t *testing.T) {
	hash := strings.Repeat("a", 64)
	const marker = "private-authentication-code"
	d := Document{Test: SummarizeTest(difftest.Report{
		SourceSide: difftest.ProductionReadonly, ReadonlyApproval: hash, Withheld: true,
		Cases: []difftest.CaseResult{{Name: "c", Source: []difftest.Observed{{Kind: "value", ValueMAC: marker}}}},
	})}
	if err := d.Summarize(); err != nil {
		t.Fatal(err)
	}
	js, md, err := d.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{string(js), string(md)} {
		if !strings.Contains(b, difftest.ProductionReadonly) || !strings.Contains(b, hash) || strings.Contains(b, marker) {
			t.Fatal("incorrect disclosure in review")
		}
	}
	if !strings.Contains(string(md), "生产源只读测试授权摘要") {
		t.Fatal("Markdown omits the approval section")
	}
}

func TestReviewWithholdsSensitiveDispositionText(t *testing.T) {
	const marker = "private-disposition-marker"
	d := Document{Safety: Safety{Sensitive: true}, Disposition: Disposition{
		Reason: marker, Destination: marker, Testing: []disposition.TestPlan{{Risk: "multiple_result_sets", Plan: marker}},
		Differences: []disposition.Difference{{ID: disposition.Novel, Impact: marker, Reason: marker, Description: marker}},
	}}
	js, md, err := d.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{string(js), string(md)} {
		if strings.Contains(body, marker) || !strings.Contains(body, "multiple_result_sets") || !strings.Contains(body, disposition.Novel) {
			t.Fatal("review disclosed sensitive free text or omitted a risk identifier")
		}
	}
	if !strings.Contains(string(md), "**目录外的新差异（novel）**") {
		t.Fatal("novel differences require a prominent warning even with redactions")
	}
	if d.Disposition.Differences[0].Impact != marker || d.Disposition.Testing[0].Plan != marker {
		t.Fatal("rendering mutated the signed proposal")
	}
}
