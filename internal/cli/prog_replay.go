package cli

import (
	"maps"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// afterReplay checks the original reviewed bytes again. A procedure can
// commit and force the sandbox to recreate its tables. In that one case,
// sign the new physical digests alongside a proof of the original review.
func (s *subject) afterReplay(d review.Document, before workspace.Inputs) (review.Document, *review.Rebuild, error) {
	now, err := s.reviewDocument(false, d.Binding.VerificationMode == disposition.CompiledOnly)
	if err != nil || s.releaseable(now) != nil || !sandbox.SameReadback(*d.Compile.Readback, *now.Compile.Readback) {
		return now, nil, artifact.ErrInvalid
	}
	var rebuilt *review.Rebuild
	after := workspace.ApprovalInputs(s.inputs)
	if !maps.Equal(before, after) {
		rebuilt = &review.Rebuild{ReviewHash: d.ReviewHash, Dependencies: before[workspace.InDependencies],
			TestDependencies: before[workspace.InTestDependencies]}
		after[workspace.InDependencies], after[workspace.InTestDependencies] = rebuilt.Dependencies, rebuilt.TestDependencies
		if !maps.Equal(before, after) {
			return now, nil, artifact.ErrInvalid
		}
	}
	original, err := s.originalReview(now, rebuilt)
	if err != nil || original.ReviewHash != d.ReviewHash {
		return now, nil, artifact.ErrInvalid
	}
	_, err = s.checkReview(original)
	return now, rebuilt, err
}

// originalReview reconstructs the earlier approval projection without ever
// treating the two registrations as interchangeable. Both physical digests
// must change together and the replay must have witnessed the rebuild.
func (s *subject) originalReview(now review.Document, x *review.Rebuild) (review.Document, error) {
	if x == nil {
		return now, nil
	}
	in := workspace.ApprovalInputs(s.inputs)
	if now.Binding.VerificationMode != disposition.Tested || s.space.Kind != inventory.Procedure ||
		now.Test == nil || now.Compile == nil || len(now.Context.Relations) == 0 ||
		!slices.ContainsFunc(now.Test.Cases, func(k review.TestCase) bool { return k.TargetRebuilt }) ||
		!review.Digest(x.Dependencies) || !review.Digest(x.TestDependencies) ||
		!review.Digest(in[workspace.InDependencies]) || !review.Digest(in[workspace.InTestDependencies]) ||
		in[workspace.InDependencies] == x.Dependencies || in[workspace.InTestDependencies] == x.TestDependencies {
		return now, artifact.ErrInvalid
	}
	in[workspace.InDependencies], in[workspace.InTestDependencies] = x.Dependencies, x.TestDependencies
	compiled := *now.Compile
	compiled.Inputs = workspace.StageInputs("compile", in)
	now.Compile = &compiled
	var err error
	now.Binding.EvidenceHash, err = approvalEvidence(in, compiled.Readback)
	if err != nil || now.Summarize() != nil || now.ReviewHash != x.ReviewHash {
		return now, artifact.ErrInvalid
	}
	return now, nil
}
