package review

import (
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
)

const (
	DocumentVersion   = 1
	ProvenanceVersion = 1
)

type Provenance struct {
	FormatVersion int    `json:"format_version"`
	Agent         string `json:"agent"`
	Model         string `json:"model"`
	SkillVersion  string `json:"skill_version"`
	Iterations    int    `json:"iterations"`
}

type Audit struct {
	Notes          string      `json:"notes"`
	NotesHash      string      `json:"notes_sha256,omitempty"`
	Origin         string      `json:"origin"`
	Format         string      `json:"provenance_format"`
	ProvenanceHash string      `json:"provenance_sha256,omitempty"`
	Provenance     *Provenance `json:"provenance,omitempty"`
}

// An invalid self-report is visible to the reviewer and supplies no facts.
func SelfReport(notes, raw []byte) Audit {
	a := Audit{Notes: string(notes), Origin: "self_reported", Format: "absent"}
	if notes != nil {
		a.NotesHash = artifact.SHA256(notes)
	}
	if raw != nil {
		a.ProvenanceHash = artifact.SHA256(raw)
		a.Format = "invalid"
		var p Provenance
		if artifact.Decode(raw, &p) == nil && p.FormatVersion == ProvenanceVersion &&
			Name(p.Agent) && Name(p.Model) && Name(p.SkillVersion) && p.Iterations >= 0 {
			a.Format = "valid"
			a.Provenance = &p
		}
	}
	return a
}

// Safety carries locations only, never matched text. The source scanner can
// populate this alongside the context without changing the decision format.
type Safety struct {
	Sensitive      bool           `json:"sensitive"`
	FixtureMode    string         `json:"fixture_mode"`
	ScanStatus     string         `json:"secret_scan_status"`
	SampleApproval string         `json:"sample_approval"`
	Notices        []string       `json:"notices"`
	Findings       []lint.Finding `json:"secret_findings"`
}

type Document struct {
	FormatVersion int               `json:"format_version"`
	ReviewHash    string            `json:"review_hash"`
	Binding       Binding           `json:"binding"`
	Name          string            `json:"qualified_name"`
	Namespace     string            `json:"target_namespace"`
	Source        string            `json:"source_sql"`
	Target        string            `json:"target_sql"`
	Disposition   Disposition       `json:"disposition"`
	Context       progctx.Context   `json:"context"`
	Audit         Audit             `json:"audit"`
	Safety        Safety            `json:"safety"`
	Lint          *lint.Report      `json:"lint,omitempty"`
	Compile       *sandbox.Report   `json:"compile,omitempty"`
	Test          *TestSummary      `json:"test,omitempty"`
	TestFiles     map[string]string `json:"test_file_sha256"`
	Waivers       difftest.Waivers  `json:"waivers"`
	Uncovered     []string          `json:"uncovered_branches"`
	Risks         []string          `json:"risks"`
}

// Summarize includes waived branches as uncovered. A person may accept a
// gap, but that does not turn it into a case.
func (d *Document) Summarize() error {
	d.FormatVersion = DocumentVersion
	d.Uncovered = []string{}
	d.Risks = []string{"declared_coverage_only", "equivalence_limited_to_cases", "permissions_and_application_behavior_unverified"}
	d.Risks = append(d.Risks, d.Context.Reasons...)
	d.Risks = append(d.Risks, d.Context.Source.Features...)
	for _, a := range d.Context.Target.Parameters {
		d.Risks = append(d.Risks, a.Behavior...)
	}
	if a := d.Context.Target.Returns; a != nil {
		d.Risks = append(d.Risks, a.Behavior...)
	}
	if d.Safety.ScanStatus == "not_run" {
		d.Risks = append(d.Risks, "secret_scan_not_run")
	}
	if d.Safety.Sensitive {
		d.Risks = append(d.Risks, "sensitive_workspace")
	}
	if len(d.Safety.Findings) > 0 {
		d.Risks = append(d.Risks, "possible_secrets")
	}
	if d.Test == nil || !d.Test.Passed() {
		d.Risks = append(d.Risks, "not_tested")
	}
	if d.Test != nil {
		if d.Test.Coverage.Status == "unknown" {
			d.Risks = append(d.Risks, "coverage_unknown")
		}
		for _, b := range d.Test.Coverage.Branches {
			if len(b.Cases) == 0 {
				d.Uncovered = append(d.Uncovered, b.ID)
			}
			if b.Waived != "" {
				d.Risks = append(d.Risks, "uncovered_branch_waived")
			}
		}
		for _, k := range d.Test.Cases {
			if len(k.Masked) > 0 {
				d.Risks = append(d.Risks, "observation_masked")
			}
		}
	}
	slices.Sort(d.Risks)
	d.Risks = slices.Compact(d.Risks)
	var err error
	d.ReviewHash, err = d.Binding.Hash()
	return err
}

func (d Document) Encode() ([]byte, []byte, error) {
	if !utf8.ValidString(d.Source) || !utf8.ValidString(d.Target) {
		return nil, nil, artifact.ErrInvalid
	}
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return append(data, '\n'), d.markdown(), nil
}
