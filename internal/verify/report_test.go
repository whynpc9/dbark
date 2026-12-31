package verify

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
)

func TestReportVersionAndLossDisclosure(t *testing.T) {
	// The artifact decoder requires an exact round trip, including which
	// fields are present. Older runs have neither of the new fields.
	for _, tc := range []struct {
		name              string
		r                 Report
		core, transformed bool
	}{
		{"previous", Report{FormatVersion: 1}, true, false},
		{"previous with changes", Report{FormatVersion: 1, Conclusion: "passed", LossReport: []Loss{}}, false, false},
		{"new without conclusion", Report{FormatVersion: FormatVersion, LossReport: []Loss{}}, false, false},
		{"new without loss report", Report{FormatVersion: FormatVersion, Conclusion: "passed"}, false, false},
		{"new", Report{FormatVersion: FormatVersion, Conclusion: "incomplete", LossReport: []Loss{}}, true, true},
		{"unknown version", Report{FormatVersion: 99, Conclusion: "passed", LossReport: []Loss{}}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := newReport(load.Run{}, plan.Plan{}, capture.Manifest{})
			report.FormatVersion, report.Conclusion, report.LossReport = tc.r.FormatVersion, tc.r.Conclusion, tc.r.LossReport
			raw, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte(`"loss_report":[]`)) != (tc.r.LossReport != nil) ||
				bytes.Contains(raw, []byte(`"conclusion":`)) != (tc.r.Conclusion != "") {
				t.Fatal("unexpected report fields")
			}
			var r Report
			if err := artifact.Decode(raw, &r); err != nil {
				t.Fatal(err)
			}
			if r.compatibleWith(plan.Rules) != tc.core || r.compatibleWith(plan.LegacyRules) != tc.core ||
				r.compatibleWith(plan.TransformRules) != tc.transformed {
				t.Fatal("incorrect report compatibility")
			}
		})
	}
}
