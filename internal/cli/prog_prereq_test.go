package cli

import (
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
)

func TestPrerequisiteTestEvidence(t *testing.T) {
	suite, result := artifact.SHA256([]byte("suite")), artifact.SHA256([]byte("result"))
	d := review.Document{
		Binding: review.Binding{
			VerificationMode: disposition.Tested, CatalogVersion: disposition.CatalogVersion,
			ItemApprovals: []string{}, ApprovedDifferences: []string{}, TestSuiteHash: suite, TestResultHash: result,
		},
		Test: &review.TestSummary{Status: "tested", SuiteHash: suite, ResultHash: result},
	}
	d.Context.Target.Kind = inventory.ScalarFunction
	if !testedPrerequisite(d) {
		t.Fatal("missing scalar test evidence")
	}
	for name, change := range map[string]func(*review.Document){
		"trigger":       func(d *review.Document) { d.Test.Trigger = &difftest.TriggerEvidence{} },
		"other_kind":    func(d *review.Document) { d.Context.Target.Kind = inventory.Trigger },
		"stale_result":  func(d *review.Document) { d.Test.ResultHash = suite },
		"stale_suite":   func(d *review.Document) { d.Binding.TestSuiteHash = result },
		"stale_catalog": func(d *review.Document) { d.Binding.CatalogVersion-- },
		"failed":        func(d *review.Document) { d.Test.Status = "test_failed" },
		"untested":      func(d *review.Document) { d.Test = nil },
	} {
		t.Run(name, func(t *testing.T) {
			q, summary := d, *d.Test
			q.Test = &summary
			change(&q)
			if testedPrerequisite(q) {
				t.Fatal("invalid prerequisite evidence")
			}
		})
	}
}

func TestPrerequisiteSandboxCalls(t *testing.T) {
	routines := []progctx.Routine{
		{StableID: "1", Target: progctx.Target{Name: "a"}},
		{StableID: "2", Target: progctx.Target{Name: "b"}},
	}
	needs := []string{"2", "1"}
	deps := []sandbox.Dependency{{Name: "b"}, {Name: "a"}}
	if !exactCalls(nil, nil, nil) || !exactCalls(routines, needs, deps) {
		t.Fatal("exact catalog bindings refused")
	}
	if exactCalls(routines, needs, deps[:1]) || exactCalls(routines, needs, []sandbox.Dependency{{Name: "b"}, {Name: "b"}}) ||
		exactCalls(routines, []string{"1", "3"}, deps) || exactCalls(routines, needs, []sandbox.Dependency{{Name: "b"}, {Name: "A"}}) ||
		exactCalls(routines[:1], needs[:1], deps) {
		t.Fatal("accepted omitted, duplicate or substituted dependency")
	}
}
