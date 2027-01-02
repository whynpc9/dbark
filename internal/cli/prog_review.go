package cli

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"unicode/utf16"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/secretscan"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// Keep the untested warning visible even when an operator reads only
// command output, without exposing any part of the private review.
type verificationMode struct {
	Mode    string `json:"verification_mode"`
	Warning string `json:"warning,omitempty"`
}

func (v verificationMode) String() string {
	if v.Warning != "" {
		return v.Mode + " (" + v.Warning + ")"
	}
	return v.Mode
}

func progReview(c *progCall) int {
	untested := c.flags.Bool("compiled-only", false, "review an explicitly accepted untested compile (未经差分测试)")
	if !c.parse(1, 1) {
		return c.misuse()
	}
	s, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer s.Close()
	d, err := s.reviewDocument(true, *untested)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	doc, md, err := d.Encode()
	if err == nil {
		err = s.space.Review(doc, md)
	}
	if err != nil {
		return c.fail(err, Unsafe)
	}
	mode := verificationMode{d.Binding.VerificationMode, d.Binding.Warning}
	return c.emit(struct {
		stateResult
		verificationMode
		Hash     string `json:"review_hash"`
		JSON     string `json:"json_file"`
		Markdown string `json:"markdown_file"`
		Origin   string `json:"provenance"`
		Format   string `json:"provenance_format"`
	}{s.state("review_ready"), mode, d.ReviewHash, workspace.ReviewFile, workspace.ReviewMD, d.Audit.Origin, d.Audit.Format},
		fmt.Sprintf("%s %s, %s, review hash %s", workspace.ReviewFile, workspace.ReviewMD, mode, d.ReviewHash), OK)
}

// Only review reads the agent's audit files. An approval never depends on
// whether those files exist, parse, or have changed since the review.
func (s *subject) reviewDocument(audit, compiledOnly bool) (review.Document, error) {
	d := review.Document{Name: s.space.QualifiedName, Namespace: s.builder.plan.Target.Namespace, Context: s.context,
		Target: string(s.target), TestFiles: map[string]string{}, Waivers: difftest.Waivers{}, Safety: s.reviewSafety()}
	if s.oversize {
		return d, workspace.ErrTooLarge
	}
	source, err := s.space.Read(workspace.SourceFile)
	if err != nil || artifact.SHA256(source) != s.space.Object.Definition.SHA256 {
		return d, artifact.ErrInvalid
	}
	d.Source = string(source)
	if d.Disposition, err = s.proposal(); err != nil {
		return d, err
	}
	if audit {
		notes, notesErr := s.space.Agent(workspace.NotesFile)
		raw, provenanceErr := s.space.Agent(workspace.ProvenanceFile)
		if errors.Is(notesErr, workspace.ErrSensitivePermissions) || errors.Is(provenanceErr, workspace.ErrSensitivePermissions) {
			return d, workspace.ErrSensitivePermissions
		}
		d.Audit = review.SelfReport(notes, raw)
		if notesErr != nil {
			d.Audit.Notes, d.Audit.NotesHash = "代理说明不可读或超出限制。", ""
		}
		if provenanceErr != nil {
			d.Audit.Format, d.Audit.Provenance, d.Audit.ProvenanceHash = "invalid", nil, ""
		}
	}
	tests, err := s.space.Tests()
	if err != nil || tests.Hash != s.inputs[workspace.InTests] {
		return d, artifact.ErrInvalid
	}
	for file, raw := range tests.Files {
		d.TestFiles[file] = artifact.SHA256(raw)
	}
	raw, err := s.space.Waivers()
	if err != nil {
		return d, err
	}
	w, err := difftest.DecodeWaivers(raw, s.space.StableID)
	if err != nil {
		return d, err
	}
	d.Waivers = append(d.Waivers, w.For(s.inputs[workspace.InSource], s.inputs[workspace.InTarget])...)
	if err := s.reports(&d); err != nil {
		return d, err
	}
	conditions, gateErr := s.releaseConditions(compiledOnly)
	if gateErr != nil {
		// A draft review may show missing evidence. It cannot be signed.
		if compiledOnly || !audit {
			return d, gateErr
		}
		conditions = disposition.Conditions{Mode: "pending", Catalog: disposition.CatalogVersion, Differences: []string{}, Decisions: []string{}}
	}
	d.Items = []review.Item{}
	if len(conditions.Decisions) != 0 {
		r, err := s.decisions()
		if err != nil {
			return d, err
		}
		for _, item := range r.Decisions.Items {
			if slices.Contains(conditions.Decisions, item.Hash) {
				d.Items = append(d.Items, review.Item{Kind: item.Kind, Item: item.Item, Hash: item.Hash})
			}
		}
		if len(d.Items) != len(conditions.Decisions) {
			return d, artifact.ErrInvalid
		}
	}
	s.inputs[workspace.InVerificationMode] = conditions.Mode
	d.Binding, err = s.binding(d, conditions)
	if err == nil {
		err = d.Summarize()
	}
	return d, err
}

// Keep review privacy separate from the contents of fixtures. Only
// summaries and locations belong here, never samples or scanner matches.
func (s *subject) reviewSafety() review.Safety {
	p := s.space.ReviewPrivacy()
	safety := review.Safety{FixtureMode: p.FixtureMode, Sensitive: p.Sensitive, SecretScan: p.SecretScan,
		TargetScan:     secretscan.Scan(string(s.target), secretscan.Options{File: workspace.TargetFile}),
		SampleApproval: "none", Notices: p.Notices}
	if p.SampleApproval != nil {
		safety.SampleApproval, safety.SampleApprovalHash = "approved", p.SampleApproval.ApprovalHash
	}
	return safety
}

// Only display reports for the current inputs. Stale successes must never
// appear next to code or cases that have already changed.
func (s *subject) reports(d *review.Document) error {
	current := func(name string) bool {
		e, ok := s.space.Evidence[name]
		return ok && workspace.Matches(name, e.Inputs, s.inputs)
	}
	id := s.space.StableID
	if current("lint") {
		var r lint.Report
		if s.space.Result("lint", &r) != nil || r.FormatVersion != lint.ReportVersion || r.StableID != id ||
			r.Rules != s.dialect.Rules || !workspace.Matches("lint", r.Inputs, s.inputs) {
			return artifact.ErrInvalid
		}
		r.Inputs = workspace.StageInputs("lint", r.Inputs)
		d.Lint = &r
	}
	if current("compile") {
		var r sandbox.Report
		if s.space.Result("compile", &r) != nil || r.FormatVersion != sandbox.CompileVersion || r.StableID != id ||
			r.TargetSHA256 != s.inputs[workspace.InTarget] || r.Registration != s.inputs[workspace.InSandbox] ||
			!workspace.Matches("compile", r.Inputs, s.inputs) {
			return artifact.ErrInvalid
		}
		for i := range r.Diagnostics {
			r.Diagnostics[i].Message = "" // Server text may quote a literal.
		}
		r.Inputs = workspace.StageInputs("compile", r.Inputs)
		d.Compile = &r
	}
	if current("test") {
		r, err := s.testReport()
		if err != nil {
			return err
		}
		s.inputs[workspace.InResult] = r.ResultHash
		d.Test = review.SummarizeTest(r)
	}
	return nil
}

// The chosen side must match both the current registration or local signed
// decision and the observed result. Replays authenticate the signer again.
func (s *subject) matchesSource(r difftest.Report, sensitive bool) bool {
	if r.SourceSide != s.inputs[workspace.InSourceSide] || r.ReadonlyApproval != s.inputs[workspace.InReadonlyApproval] || r.Twin != s.inputs[workspace.InTwin] {
		return false
	}
	switch r.SourceSide {
	case difftest.SourceTwin:
		return s.twin != nil && s.twin.Hash == r.Twin && r.ReadonlyApproval == "" && r.Withheld == sensitive
	case difftest.ProductionReadonly:
		return (s.space.Object.Kind == inventory.ScalarFunction || s.space.Object.Kind == inventory.InlineTableFunction) &&
			len(s.context.Relations) == 0 && r.Twin == "" && r.Withheld && review.Digest(r.ReadonlyApproval)
	}
	return false
}

func (s *subject) binding(d review.Document, g disposition.Conditions) (review.Binding, error) {
	in := s.inputs
	b := review.Binding{FormatVersion: review.Version, RunID: s.root.RunID, StableID: s.space.StableID, PlanHash: s.root.PlanHash,
		ObjectDigest: s.space.ObjectDigest, SourceDefHash: in[workspace.InSource], TargetSQLHash: in[workspace.InTarget],
		DispositionHash: in[workspace.InDisposition], TestSuiteHash: in[workspace.InTests], TestResultHash: in[workspace.InResult],
		ContextVersion: s.context.FormatVersion, ContextHash: in[workspace.InContext], CatalogVersion: g.Catalog,
		ProfileHash: s.root.ProfileID, ApprovedDifferences: g.Differences, VerificationMode: g.Mode, Warning: g.Warning, ItemApprovals: g.Decisions}
	var err error
	if b.DispositionHash == "" {
		if b.DispositionHash, err = artifact.Hash(d.Disposition); err != nil {
			return b, err
		}
	}
	var back *sandbox.Readback
	if d.Compile != nil {
		back = d.Compile.Readback
	}
	b.EvidenceHash, err = approvalEvidence(in, back)
	return b, err
}

func approvalEvidence(in workspace.Inputs, back *sandbox.Readback) (string, error) {
	return artifact.Hash(struct {
		Inputs   workspace.Inputs
		Compiled *sandbox.Readback
	}{workspace.ApprovalInputs(in), back})
}

// reviewed recomputes all decision inputs, including the private Markdown.
// A rewritten manifest cannot substitute other text under a reviewed hash.
func (s *subject) reviewed(compiledOnly bool) (review.Document, error) {
	d, err := s.reviewDocument(false, compiledOnly)
	if err != nil {
		return d, err
	}
	if err := s.releaseable(d); err != nil {
		return d, err
	}
	return s.checkReview(d)
}

func (s *subject) checkReview(d review.Document) (review.Document, error) {
	var old review.Document
	raw, err := s.space.Read(workspace.ReviewFile)
	if err != nil || artifact.Decode(raw, &old) != nil {
		return d, artifact.ErrInvalid
	}
	d.Audit = old.Audit
	json, markdown, err := d.Encode()
	md, readErr := s.space.Read(workspace.ReviewMD)
	if err != nil || readErr != nil || !bytes.Equal(json, raw) || !bytes.Equal(md, markdown) {
		return d, artifact.ErrInvalid
	}
	return d, nil
}

// Recheck the exact statement and evidence even on the offline bundle
// path. A manual object needs all its strategy decisions on the tested path.
func (s *subject) releaseable(d review.Document) error {
	g := d.Binding.Conditions()
	if !g.Valid() || len(s.context.Blockers) != 0 ||
		!review.Digest(s.inputs[workspace.InObject]) || !review.Digest(s.inputs[workspace.InDependencies]) ||
		!review.Digest(s.inputs[workspace.InTestDependencies]) ||
		s.space.Verdict.Verdict != triage.Eligible && s.space.Verdict.Verdict != triage.ManualOnly ||
		!s.root.Inventory.Complete || s.registry == nil ||
		s.registry.Migration != d.Namespace || s.registry.ProfileID != s.root.ProfileID ||
		d.Lint == nil || d.Lint.Status != "lint_ok" || len(d.Lint.Findings) > 0 ||
		d.Compile == nil || !d.Compile.Passed() || len(d.Compile.Findings) > 0 || d.Compile.Warned ||
		d.Compile.Readback == nil || !d.Compile.Readback.Valid ||
		!sandbox.Matches(s.context, s.registry.Identity.Namespace, *d.Compile.Readback) {
		return artifact.ErrInvalid
	}
	if g.Mode == disposition.CompiledOnly {
		if d.Test != nil || len(d.TestFiles)+len(d.Waivers) != 0 || !s.space.State.Reached(workspace.Compiled) {
			return artifact.ErrInvalid
		}
	} else if !s.space.State.Reached(workspace.Tested) || d.Test == nil || !d.Test.Passed() ||
		len(d.Test.PendingStrategies) != 0 || len(d.Test.Cases) == 0 ||
		d.Test.Counts[string(difftest.Equal)]+d.Test.Counts[string(difftest.EqualUnderApprovedDiff)] != len(d.Test.Cases) {
		return artifact.ErrInvalid
	}
	kind := sandbox.Function
	switch s.context.Target.Kind {
	case inventory.ScalarFunction:
	case inventory.Procedure:
		kind = sandbox.Procedure
	case inventory.Trigger:
		if g.Mode != disposition.Tested || len(g.Differences) > 0 || d.Test == nil || d.Test.SourceSide != difftest.SourceTwin ||
			d.Test.Trigger == nil || !s.matchesTrigger(d.Test.Trigger) ||
			!s.builder.plan.TriggerDeferred(s.space.StableID, d.Test.Trigger.TableID) {
			return artifact.ErrInvalid
		}
		kind = sandbox.Trigger
	default:
		return artifact.ErrInvalid
	}
	entry, ok := s.registry.Objects[s.space.StableID]
	if !ok || entry.PhysicalID <= 0 || entry.Kind != kind || entry.Name != s.context.Target.Name || entry.SQLSHA256 != d.Binding.TargetSQLHash ||
		len(s.dialect.Run(lint.Input{File: workspace.TargetFile, SQL: s.target, Context: s.context, Functions: s.builder.profile.Functions})) > 0 {
		return artifact.ErrInvalid
	}
	// SQL Server's HASHBYTES sees NVARCHAR in UTF-16LE. The prog source
	// digest is UTF-8. Both must describe exactly the same definition.
	for _, o := range s.builder.plan.Objects {
		if o.StableID == s.space.StableID && o.Kind == s.space.Object.NativeKind && o.PhysicalName() == s.context.Target.Name {
			text, err := binary.Append(nil, binary.LittleEndian, utf16.Encode([]rune(d.Source)))
			if err == nil && artifact.SHA256(text) == o.DefinitionDigest {
				return nil
			}
		}
	}
	return artifact.ErrInvalid
}
