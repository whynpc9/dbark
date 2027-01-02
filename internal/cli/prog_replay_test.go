package cli

import (
	"maps"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func TestRebuildCannotHideUnrelatedChanges(t *testing.T) {
	hash := func(v string) string { return artifact.SHA256([]byte(v)) }
	in := workspace.Inputs{
		workspace.InObject: hash("procedure"), workspace.InTarget: hash("sql"),
		workspace.InDependencies: hash("old direct"), workspace.InTestDependencies: hash("old indirect"),
		workspace.InResult: hash("result"), workspace.InConsents: hash("decisions"),
		workspace.InVerificationMode: disposition.Tested,
	}
	space := &workspace.Workspace{Meta: workspace.Meta{Kind: inventory.Procedure}}
	s := subject{space: space, inputs: maps.Clone(in)}
	d := review.Document{
		Binding: review.Binding{VerificationMode: disposition.Tested, CatalogVersion: disposition.CatalogVersion},
		Context: progctx.Context{Relations: []progctx.Relation{{StableID: "table"}}},
		Compile: &sandbox.Report{Readback: &sandbox.Readback{Valid: true}},
		Test:    &review.TestSummary{Cases: []review.TestCase{{TargetRebuilt: true}}},
	}
	var err error
	d.Binding.EvidenceHash, err = approvalEvidence(in, d.Compile.Readback)
	if err != nil || d.Summarize() != nil {
		t.Fatal("original projection")
	}
	x := review.Rebuild{ReviewHash: d.ReviewHash, Dependencies: in[workspace.InDependencies], TestDependencies: in[workspace.InTestDependencies]}
	s.inputs[workspace.InDependencies], s.inputs[workspace.InTestDependencies] = hash("new direct"), hash("new indirect")
	d.Compile.Inputs = workspace.StageInputs("compile", s.inputs)
	d.Binding.EvidenceHash, err = approvalEvidence(s.inputs, d.Compile.Readback)
	if err != nil || d.Summarize() != nil || d.ReviewHash == x.ReviewHash {
		t.Fatal("new physical evidence missing")
	}
	old, err := s.originalReview(d, &x)
	if err != nil || old.ReviewHash != x.ReviewHash || old.Compile.Inputs[workspace.InDependencies] != x.Dependencies ||
		d.Compile.Inputs[workspace.InDependencies] != s.inputs[workspace.InDependencies] {
		t.Fatal("cannot reproduce original review without changing current evidence")
	}
	for name, change := range map[string]func(*subject, *review.Document, *review.Rebuild){
		"other routine": func(s *subject, _ *review.Document, _ *review.Rebuild) { s.space.Kind = inventory.ScalarFunction },
		"unobserved":    func(_ *subject, d *review.Document, _ *review.Rebuild) { d.Test = &review.TestSummary{} },
		"no tables":     func(_ *subject, d *review.Document, _ *review.Rebuild) { d.Context.Relations = nil },
		"old indirect": func(s *subject, _ *review.Document, x *review.Rebuild) {
			s.inputs[workspace.InTestDependencies] = x.TestDependencies
		},
		"old direct": func(s *subject, _ *review.Document, x *review.Rebuild) {
			s.inputs[workspace.InDependencies] = x.Dependencies
		},
		"other SQL": func(s *subject, _ *review.Document, _ *review.Rebuild) {
			s.inputs[workspace.InTarget] = hash("another")
		},
		"other consent": func(s *subject, _ *review.Document, _ *review.Rebuild) {
			s.inputs[workspace.InConsents] = hash("another")
		},
		"other source side": func(s *subject, _ *review.Document, _ *review.Rebuild) { s.inputs[workspace.InSourceSide] = "another" },
		"other readback": func(_ *subject, d *review.Document, _ *review.Rebuild) {
			d.Compile = &sandbox.Report{Readback: &sandbox.Readback{}}
		},
		"missing result":   func(s *subject, _ *review.Document, _ *review.Rebuild) { delete(s.inputs, workspace.InResult) },
		"another document": func(_ *subject, _ *review.Document, x *review.Rebuild) { x.ReviewHash = hash("irrelevant") },
		"untested": func(_ *subject, d *review.Document, _ *review.Rebuild) {
			d.Binding.VerificationMode = disposition.CompiledOnly
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, current, proof := s, d, x
			c.inputs, c.space = maps.Clone(s.inputs), &workspace.Workspace{Meta: space.Meta}
			change(&c, &current, &proof)
			if _, err := c.originalReview(current, &proof); err == nil {
				t.Fatal("unrelated drift hidden behind a fixture rebuild")
			}
		})
	}
}
