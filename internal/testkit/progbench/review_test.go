package progbench

import (
	"testing"

	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/review"
)

func TestReviewMatchesPrivateProjection(t *testing.T) {
	in := Input{SourceHash: hash("source"), Draft: Files{"target.sql": []byte("target"), "tests/a.yaml": []byte("batch")}}
	report := difftest.Report{Rules: difftest.Rules, SuiteHash: in.Draft.SuiteHash(), ResultHash: hash("result"), Cases: []difftest.CaseResult{{
		Name: "insert", CaseSHA256: hash("case"), Verdict: difftest.Equal,
		Executed: []difftest.StatementCount{{Event: "insert", Affected: 2}},
	}}}
	for name, change := range map[string]func(*review.Document){
		"source":          func(d *review.Document) { d.Source = "stale" },
		"target":          func(d *review.Document) { d.Target = "other" },
		"missing file":    func(d *review.Document) { delete(d.TestFiles, "tests/a.yaml") },
		"extra file":      func(d *review.Document) { d.TestFiles["tests/b.yaml"] = hash("extra") },
		"file hash":       func(d *review.Document) { d.TestFiles["tests/a.yaml"] = hash("other") },
		"missing summary": func(d *review.Document) { d.Test = nil },
		"rules":           func(d *review.Document) { d.Test.Rules = "different" },
		"suite":           func(d *review.Document) { d.Test.SuiteHash = hash("suite") },
		"result":          func(d *review.Document) { d.Test.ResultHash = hash("other") },
		"trigger":         func(d *review.Document) { d.Test.Trigger = &difftest.TriggerEvidence{} },
		"case hash":       func(d *review.Document) { d.Test.Cases[0].CaseSHA256 = hash("another case") },
		"affected rows": func(d *review.Document) {
			d.Test.Cases[0].Executed = []difftest.StatementCount{{Event: "insert", Affected: 1}}
		},
	} {
		d := review.Document{Source: "source", Target: "target", TestFiles: map[string]string{"tests/a.yaml": hash("batch")}, Test: review.SummarizeTest(report)}
		d.Test.PendingStrategies = []string{}
		if !in.reviewMatches(d, report) {
			t.Fatal("valid review rejected")
		}
		change(&d)
		if in.reviewMatches(d, report) {
			t.Errorf("accepted stale review field %q", name)
		}
	}
}
