package review

import "github.com/whynpc9/dbark/internal/prog/difftest"

// TestSummary projects the private report onto its decision fields. The
// report digest still binds the observed results. Never copy the observed
// values, driver messages or fixture rows into either review document.
type TestSummary struct {
	FormatVersion int               `json:"format_version"`
	Status        string            `json:"status"`
	Rules         string            `json:"rules"`
	SourceSide    string            `json:"source_side"`
	Withheld      bool              `json:"values_withheld"`
	SuiteHash     string            `json:"test_suite_hash"`
	ResultHash    string            `json:"test_result_hash"`
	Counts        map[string]int    `json:"counts"`
	Reasons       []string          `json:"reasons"`
	Cases         []TestCase        `json:"cases"`
	Coverage      difftest.Coverage `json:"coverage"`
	Findings      []string          `json:"finding_codes"`
}

type TestCase struct {
	Name       string           `json:"name"`
	CaseSHA256 string           `json:"case_sha256"`
	Verdict    difftest.Verdict `json:"verdict"`
	Covers     []string         `json:"covers"`
	Masked     []string         `json:"masked"`
}

func (t TestSummary) Passed() bool { return t.Status == "tested" }

func SummarizeTest(r difftest.Report) *TestSummary {
	t := &TestSummary{FormatVersion: r.FormatVersion, Status: r.Status, Rules: r.Rules, SourceSide: r.SourceSide, Withheld: r.Withheld,
		SuiteHash: r.SuiteHash, ResultHash: r.ResultHash, Counts: r.Counts, Reasons: r.Reasons, Cases: []TestCase{}, Coverage: r.Coverage, Findings: []string{}}
	for _, k := range r.Cases {
		t.Cases = append(t.Cases, TestCase{k.Name, k.CaseSHA256, k.Verdict, k.Covers, k.Masked})
	}
	for _, f := range r.Findings {
		t.Findings = append(t.Findings, f.Code)
	}
	return t
}
