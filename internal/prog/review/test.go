package review

import "github.com/whynpc9/dbark/internal/prog/difftest"

// TestSummary projects the private report onto its decision fields. The
// report digest still binds the observed results. Never copy the observed
// values, driver messages or fixture rows into either review document.
type TestSummary struct {
	Trigger           *difftest.TriggerEvidence `json:"trigger,omitempty"`
	PendingStrategies []string                  `json:"pending_testing_strategies,omitempty"`
	FormatVersion     int                       `json:"format_version"`
	Status            string                    `json:"status"`
	Rules             string                    `json:"rules"`
	SourceSide        string                    `json:"source_side"`
	ReadonlyApproval  string                    `json:"readonly_approval_hash,omitempty"`
	Withheld          bool                      `json:"values_withheld"`
	SuiteHash         string                    `json:"test_suite_hash"`
	ResultHash        string                    `json:"test_result_hash"`
	Counts            map[string]int            `json:"counts"`
	Reasons           []string                  `json:"reasons"`
	Cases             []TestCase                `json:"cases"`
	Coverage          difftest.Coverage         `json:"coverage"`
	Findings          []string                  `json:"finding_codes"`
}

type TestCase struct {
	Executed      []difftest.StatementCount `json:"executed,omitempty"`
	Difference    *difftest.Difference      `json:"difference,omitempty"`
	TargetRebuilt bool                      `json:"target_fixtures_rebuilt,omitempty"`
	Name          string                    `json:"name"`
	CaseSHA256    string                    `json:"case_sha256"`
	Verdict       difftest.Verdict          `json:"verdict"`
	Covers        []string                  `json:"covers"`
	Masked        []string                  `json:"masked"`
}

func (t TestSummary) Passed() bool { return t.Status == "tested" }

func SummarizeTest(r difftest.Report) *TestSummary {
	t := &TestSummary{Trigger: r.Trigger, FormatVersion: r.FormatVersion, Status: r.Status, Rules: r.Rules, SourceSide: r.SourceSide, Withheld: r.Withheld,
		SuiteHash: r.SuiteHash, ResultHash: r.ResultHash, Counts: map[string]int{}, Reasons: r.Reasons, Cases: []TestCase{}, Coverage: r.Coverage, Findings: []string{}}
	// The semantic digest binds the verdicts and the branch-to-case map.
	// Do not trust a second, independently editable copy of either.
	byCase := map[string][]string{}
	for _, branch := range r.Coverage.Branches {
		for _, name := range branch.Cases {
			byCase[name] = append(byCase[name], branch.ID)
		}
	}
	for _, k := range r.Cases {
		t.Counts[string(k.Verdict)]++
		c := TestCase{Executed: k.Executed, Name: k.Name, CaseSHA256: k.CaseSHA256, Verdict: k.Verdict, Covers: append([]string{}, byCase[k.Name]...), Masked: k.Masked, Difference: k.Difference}
		// Only unmasked passing observations are part of the semantic digest.
		if (k.Verdict == difftest.Equal || k.Verdict == difftest.EqualUnderApprovedDiff) && len(k.Masked) == 0 {
			for _, o := range k.Target {
				if o.Isolation == difftest.Rebuild || o.Effects != nil && o.Effects.Isolation == difftest.Rebuild {
					c.TargetRebuilt = true
				}
			}
		}
		t.Cases = append(t.Cases, c)
	}
	for _, f := range r.Findings {
		t.Findings = append(t.Findings, f.Code)
	}
	t.ReadonlyApproval = r.ReadonlyApproval
	t.PendingStrategies = r.PendingStrategies
	return t
}
