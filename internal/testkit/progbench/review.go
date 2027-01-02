package progbench

import (
	"maps"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// Check the new review against the same private test and physical catalog
// evidence. Return only digests. A review is not an approval or deployment.
func (in Input) Reviewed(raw []byte, reviewHash, namespace string, r *difftest.Report) (MemberProof, error) {
	var d review.Document
	if r == nil || !r.Verifiable() || artifact.Decode(raw, &d) != nil || d.FormatVersion != review.DocumentVersion ||
		d.Safety.Sensitive || d.Safety.SecretScan.ReviewRequired || d.Safety.TargetScan.ReviewRequired ||
		len(d.Items) != 0 || len(d.Waivers) != 0 || len(d.Uncovered) != 0 || d.Lint == nil || d.Lint.Status != "lint_ok" ||
		r.SourceSide != difftest.SourceTwin || !in.reviewMatches(d, *r) {
		return MemberProof{}, artifact.ErrInvalid
	}
	b := d.Binding
	verified, err := b.Hash()
	if err != nil || verified != reviewHash || verified != d.ReviewHash || b.FormatVersion != review.Version || b.StableID != in.StableID ||
		!b.Conditions().Valid() || b.VerificationMode != disposition.Tested || len(b.ItemApprovals) != 0 ||
		b.SourceDefHash != in.SourceHash || b.TargetSQLHash != artifact.SHA256(in.Draft["target.sql"]) ||
		b.TestSuiteHash != in.Draft.SuiteHash() || b.TestResultHash != r.ResultHash || b.ProfileHash != d.Context.ProfileID ||
		b.ContextHash != r.Inputs[workspace.InContext] || b.ObjectDigest != d.Context.ObjectDigest || b.PlanHash != d.Context.PlanHash {
		return MemberProof{}, artifact.ErrInvalid
	}
	compiled := d.Compile
	if compiled == nil || !compiled.Passed() || compiled.FormatVersion != sandbox.CompileVersion || compiled.StableID != in.StableID ||
		compiled.Registration != r.Sandbox || compiled.TargetSHA256 != b.TargetSQLHash || !workspace.Matches("compile", compiled.Inputs, r.Inputs) ||
		compiled.Readback == nil || !sandbox.Matches(d.Context, namespace, *compiled.Readback) {
		return MemberProof{}, artifact.ErrInvalid
	}
	back, err := artifact.Hash(compiled.Readback)
	if err != nil {
		return MemberProof{}, err
	}
	coverage, err := artifact.Hash(r.Coverage)
	if err != nil {
		return MemberProof{}, err
	}
	return MemberProof{SourceID: b.StableID, TargetID: r.Inputs[workspace.InObject], Definition: b.SourceDefHash,
		Translation: b.TargetSQLHash, Readback: back, Dependencies: r.Inputs[workspace.InTestDependencies], Coverage: coverage}, nil
}

// A review is a second projection of the same private report. Check the
// actual text, every file digest and the projected cases, including DML.
func (in Input) reviewMatches(d review.Document, r difftest.Report) bool {
	tests := map[string]string{}
	for name, raw := range in.Draft {
		if testFile.MatchString(name) {
			tests[name] = artifact.SHA256(raw)
		}
	}
	// Compare the wire projections. Optional empty slices can be omitted
	// when the CLI writes the document and decoded back as nil.
	want, err := artifact.Hash(review.SummarizeTest(r))
	if err != nil {
		return false
	}
	got, err := artifact.Hash(d.Test)
	return err == nil && got == want && artifact.SHA256([]byte(d.Source)) == in.SourceHash && d.Target == string(in.Draft["target.sql"]) &&
		maps.Equal(tests, d.TestFiles)
}
