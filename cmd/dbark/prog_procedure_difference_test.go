//go:build dm8

package main_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

const divisionName = "dbo.p_divide"
const divisionSource = `CREATE PROCEDURE dbo.p_divide @amount int, @divisor int, @quotient decimal(12,2) OUTPUT AS
BEGIN
 SET @quotient=@amount/@divisor;
END
GO
`

// SQL Server truncates the integer quotient before assigning it to a
// decimal. This deliberate reimplementation keeps the fractional part.
const divisionTarget = `CREATE PROCEDURE "p_divide"(AMOUNT INT, DIVISOR INT, QUOTIENT IN OUT DECIMAL(12,2)) AS
BEGIN
 QUOTIENT := CAST(AMOUNT AS DECIMAL(12,2))/DIVISOR;
END;`

func (f *programFixture) approveDivision(t *testing.T) {
	t.Helper()
	const observations = "\nobserve: {out_params: true, tables: [], result_sets: [], error: true}"
	cases := []corpusCase{
		{"positive", "call: {arguments: {amount: 3, divisor: 2, quotient: null}}" + observations},
		{"negative", "call: {arguments: {amount: -3, divisor: 2, quotient: null}}" + observations},
		{"exact", "call: {arguments: {amount: 4, divisor: 2, quotient: null}}" + observations},
	}
	f.a.Write(t, divisionName, "tests/cases.yaml", procedureSuite(t, f.diffRun, divisionName, cases))
	f.compile(t, divisionName, divisionTarget)
	r := f.test(t, 6, divisionName)
	if r.reason("positive") != "differ out_params_differ" || r.reason("negative") != "differ out_params_differ" || r.reason("exact") != "equal" {
		t.Fatal("integer division was not measured on both sides")
	}
	var report difftest.Report
	data, err := artifact.ReadPrivate(f.a.Workspace(t, divisionName), workspace.ResultFile("test"), 1<<20)
	if err != nil || artifact.Decode(data, &report) != nil || !report.ValidHash() {
		t.Fatal("missing division observations")
	}
	proposal := disposition.Plan{FormatVersion: disposition.FormatVersion, Strategy: disposition.Reimplement,
		Reason: "preserve fractional quotient"}
	for _, k := range report.Cases {
		if k.Difference == nil {
			continue
		}
		proposal.Differences = append(proposal.Differences, disposition.Difference{ID: "integer_division", Case: k.Name,
			Observation: k.Difference.Observation, Hash: k.Difference.Hash, Reason: "fractional quotient", Impact: "report output only"})
	}
	if len(proposal.Differences) != 2 || proposal.Differences[0].Hash == proposal.Differences[1].Hash {
		t.Fatal("the integer division scopes must be distinct")
	}
	text, err := json.Marshal(proposal)
	if err != nil {
		t.Fatal(err)
	}
	f.a.Write(t, divisionName, "disposition.json", string(text))
	f.compile(t, divisionName, divisionTarget)
	f.test(t, 6, divisionName)
	confirmConsent(t, f.diffRun, divisionName, 0, "[dbo].[p_divide]\n", "--difference", "positive")
	r = f.test(t, 6, divisionName)
	if r.reason("positive") != "equal_under_approved_diff" || r.reason("negative") != "differ out_params_differ" {
		t.Fatal("one decision authorized a different case")
	}
	confirmConsent(t, f.diffRun, divisionName, 0, "[dbo].[p_divide]\n", "--difference", "negative")
	f.test(t, 0, divisionName)
	v := f.run(t, 0, "review", divisionName)
	data, err = artifact.ReadPrivate(f.a.Workspace(t, divisionName), workspace.ReviewFile, 32<<20)
	var d review.Document
	if err != nil || artifact.Decode(data, &d) != nil || d.ReviewHash != v["review_hash"] || d.Test == nil ||
		d.Disposition.Strategy != disposition.Reimplement || d.Test.Counts[string(difftest.EqualUnderApprovedDiff)] != 2 ||
		d.Test.Counts[string(difftest.Equal)] != 1 || len(d.Items) != 2 || !slices.Equal(d.Binding.ApprovedDifferences, []string{"integer_division"}) {
		t.Fatal("incorrect grouping of approved differences")
	}
	f.operator(t, 0, f.signArgs(divisionName, d)...)
	f.approval(t, divisionName, d, review.Signed)
}
