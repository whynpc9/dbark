package verify

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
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
		{"previous with disclosure", Report{FormatVersion: 2, Conclusion: "passed", LossReport: []Loss{}}, true, true},
		{"previous with scope", Report{FormatVersion: 3, Conclusion: "passed", LossReport: []Loss{}}, true, true},
		{"previous with structure", Report{FormatVersion: 4, Conclusion: "passed", LossReport: []Loss{}}, true, true},
		{"previous with generators", Report{FormatVersion: 5, Conclusion: "passed", LossReport: []Loss{}}, true, true},
		{"previous with views", Report{FormatVersion: 8, Conclusion: "passed", LossReport: []Loss{}}, true, true},
		{"previous with protected fingerprints", Report{FormatVersion: 6, Conclusion: "passed", LossReport: []Loss{}}, true, true},
		{"new without conclusion", Report{FormatVersion: FormatVersion, LossReport: []Loss{}}, false, false},
		{"new without loss report", Report{FormatVersion: FormatVersion, Conclusion: "passed"}, false, false},
		{"new", Report{FormatVersion: FormatVersion, Conclusion: "incomplete", LossReport: []Loss{}}, true, true},
		{"unknown version", Report{FormatVersion: 99, Conclusion: "passed", LossReport: []Loss{}}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := newReport(load.Run{}, plan.Plan{}, capture.Manifest{})
			report.FormatVersion, report.Conclusion, report.LossReport = tc.r.FormatVersion, tc.r.Conclusion, tc.r.LossReport
			if tc.r.FormatVersion >= fingerprintVersion {
				report.Fingerprints = fingerprintScheme
			}
			if tc.r.FormatVersion < generatorVersion {
				report.Generators = nil
			}
			if tc.r.FormatVersion < 4 {
				report.StructureChanges = nil
			}
			if tc.r.FormatVersion < 3 {
				report.ScopeReport = nil
			}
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
			if r.compatibleWith(plan.Plan{Contract: plan.Contract{FormatVersion: 2, Rules: plan.Rules}}) != tc.core ||
				r.compatibleWith(plan.Plan{Contract: plan.Contract{FormatVersion: 1, Rules: plan.LegacyRules}}) != tc.core ||
				r.compatibleWith(plan.Plan{Contract: plan.Contract{FormatVersion: 3, Rules: plan.TransformRules}}) != tc.transformed ||
				r.compatibleWith(plan.Plan{Contract: plan.Contract{FormatVersion: 4, Rules: plan.Rules}}) != (tc.core && r.FormatVersion >= 3) ||
				r.compatibleWith(plan.Plan{Contract: plan.Contract{FormatVersion: 5, Rules: plan.Rules}}) != (tc.core && r.FormatVersion >= 4) ||
				r.compatibleWith(plan.Plan{Contract: plan.Contract{FormatVersion: 6, Rules: plan.Rules}}) != (tc.core && r.FormatVersion >= generatorVersion) {
				t.Fatal("incorrect report compatibility")
			}
		})
	}
}

func TestProgramScopeRequiresItsOwnReportVersion(t *testing.T) {
	p := plan.Plan{Contract: plan.Contract{FormatVersion: plan.ViewVersion}}
	r := newReport(load.Run{}, p, capture.Manifest{}).public([]byte("test"))
	r.FormatVersion = viewVersion
	if !r.compatibleWith(p) {
		t.Fatal("view report rejected")
	}
	r.Programmability = &deploy.Checklist{FormatVersion: deploy.ReportVersion, Objects: []deploy.Object{}}
	if r.compatibleWith(p) {
		t.Fatal("program evidence on an older report")
	}
	r.FormatVersion = FormatVersion
	if !r.compatibleWith(p) {
		t.Fatal("current format rejected")
	}
}
