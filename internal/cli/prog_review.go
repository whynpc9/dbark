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
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/secretscan"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func progReview(c *progCall) int {
	if !c.parse(1, 1) {
		return c.misuse()
	}
	s, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer s.Close()
	d, err := s.reviewDocument(true)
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
	return c.emit(struct {
		stateResult
		Hash     string `json:"review_hash"`
		JSON     string `json:"json_file"`
		Markdown string `json:"markdown_file"`
		Origin   string `json:"provenance"`
		Format   string `json:"provenance_format"`
	}{s.state("review_ready"), d.ReviewHash, workspace.ReviewFile, workspace.ReviewMD, d.Audit.Origin, d.Audit.Format},
		fmt.Sprintf("%s %s, review hash %s", workspace.ReviewFile, workspace.ReviewMD, d.ReviewHash), OK)
}

// Only review reads the agent's audit files. An approval never depends on
// whether those files exist, parse, or have changed since the review.
func (s *subject) reviewDocument(audit bool) (review.Document, error) {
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
	disposition, err := s.disposition()
	if err != nil {
		return d, err
	}
	if d.Disposition, err = review.ParseDisposition(disposition); err != nil {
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
	d.Binding, err = s.binding(d)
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
		var r difftest.Report
		if s.space.Result("test", &r) != nil || !r.ValidHash() || r.FormatVersion != difftest.ReportVersion || r.StableID != id ||
			r.Rules != difftest.Rules || !s.matchesSource(r, d.Safety.Sensitive) || r.Sandbox != s.inputs[workspace.InSandbox] ||
			r.SourceSHA256 != s.inputs[workspace.InSource] || r.TargetSHA256 != s.inputs[workspace.InTarget] || r.SuiteHash != s.inputs[workspace.InTests] ||
			!workspace.Matches("test", r.Inputs, s.inputs) {
			return artifact.ErrInvalid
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
		return r.Twin == "" && r.Withheld && review.Digest(r.ReadonlyApproval)
	}
	return false
}

func (s *subject) binding(d review.Document) (review.Binding, error) {
	in := s.inputs
	b := review.Binding{FormatVersion: review.Version, RunID: s.root.RunID, StableID: s.space.StableID, PlanHash: s.root.PlanHash,
		ObjectDigest: s.space.ObjectDigest, SourceDefHash: in[workspace.InSource], TargetSQLHash: in[workspace.InTarget],
		DispositionHash: in[workspace.InDisposition], TestSuiteHash: in[workspace.InTests], TestResultHash: in[workspace.InResult],
		ContextVersion: s.context.FormatVersion, ContextHash: in[workspace.InContext], CatalogVersion: review.CatalogVersion,
		ProfileHash: s.root.ProfileID, ApprovedDifferences: []string{}}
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
	b.EvidenceHash, err = artifact.Hash(struct {
		Inputs   workspace.Inputs
		Compiled *sandbox.Readback
	}{workspace.ApprovalInputs(in), back})
	return b, err
}

// reviewed recomputes all decision inputs, including the private Markdown.
// A rewritten manifest cannot substitute other text under a reviewed hash.
func (s *subject) reviewed() (review.Document, error) {
	d, err := s.reviewDocument(false)
	if err != nil {
		return d, err
	}
	if err := s.tested(d); err != nil {
		return d, err
	}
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

// tested is the only eligible mode in this version. Recheck the actual
// statement against the fresh context, even on the offline bundle path.
func (s *subject) tested(d review.Document) error {
	if !s.space.State.Reached(workspace.Tested) || s.space.Verdict.Verdict != triage.Eligible ||
		s.context.Target.Kind != inventory.ScalarFunction || !s.root.Inventory.Complete || s.registry == nil ||
		s.registry.Migration != d.Namespace || s.registry.ProfileID != s.root.ProfileID ||
		d.Lint == nil || d.Lint.Status != "lint_ok" || len(d.Lint.Findings) > 0 ||
		d.Compile == nil || !d.Compile.Passed() || len(d.Compile.Findings) > 0 || d.Compile.Warned ||
		d.Compile.Readback == nil || !d.Compile.Readback.Valid ||
		!sandbox.Matches(s.context, s.registry.Identity.Namespace, *d.Compile.Readback) ||
		d.Test == nil || !d.Test.Passed() || len(d.Test.Findings) > 0 || len(d.Test.Reasons) > 0 ||
		d.Test.Coverage.Basis != difftest.Declared || d.Test.Coverage.Status != "complete" && d.Test.Coverage.Status != "waived" || len(d.Test.Coverage.Uncovered) > 0 ||
		len(d.Test.Cases) == 0 || d.Test.Counts[string(difftest.Equal)] != len(d.Test.Cases) ||
		slices.ContainsFunc(d.Test.Cases, func(k review.TestCase) bool { return k.Verdict != difftest.Equal }) {
		return artifact.ErrInvalid
	}
	entry, ok := s.registry.Objects[s.space.StableID]
	if !ok || entry.PhysicalID <= 0 || entry.Kind != sandbox.Function || entry.Name != s.context.Target.Name || entry.SQLSHA256 != d.Binding.TargetSQLHash ||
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
