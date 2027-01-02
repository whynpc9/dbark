package disposition

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
)

const (
	ConsentVersion = 1
	Behavior       = "behavior_difference"
	Testing        = "testing_strategy"
	CompiledOnly   = "compiled_only"
	Untested       = "未经差分测试"
)

// Basis identifies the exact proposal and test environment. The object
// digest covers the signature, dependencies and original session options.
// Context also binds the plan and privacy policy. A table rebuilt from that
// plan has a fresh physical identity, verified separately at each stage.
type Basis struct {
	Catalog     int    `json:"catalog_version"`
	Route       string `json:"route"`
	StableID    string `json:"stable_id"`
	Source      string `json:"source_sha256"`
	Target      string `json:"target_sha256"`
	Disposition string `json:"disposition_hash,omitempty"`
	Context     string `json:"context_hash"`
	Profile     string `json:"profile_id"`
	Rules       string `json:"comparison_rules"`
	Suite       string `json:"test_suite_hash,omitempty"`
	Twin        string `json:"twin_registration_hash,omitempty"`
	Sandbox     string `json:"sandbox_registration_hash"`
	Waivers     string `json:"waivers_hash,omitempty"`
}

// Request is regenerated after the TTY confirmation. Report is the failed
// test that made this precise divergence available for review. Scope is
// the nominated test plan, exact difference, or untested compile evidence.
type Request struct {
	Basis  Basis  `json:"basis"`
	Kind   string `json:"kind"`
	Item   string `json:"item"`
	Scope  string `json:"scope_hash"`
	Report string `json:"observed_report_hash,omitempty"`
}

type Decision struct {
	Request
	Approver    string    `json:"approver"`
	Reason      string    `json:"reason"`
	At          time.Time `json:"approved_at"`
	Interactive bool      `json:"interactive"`
	Hash        string    `json:"approval_hash"`
}

type File struct {
	FormatVersion int        `json:"format_version"`
	StableID      string     `json:"stable_id"`
	Items         []Decision `json:"items"`
}

func (d Decision) sum() string { d.Hash = ""; h, _ := artifact.Hash(d); return h }

func (d Decision) valid(id string) bool {
	b := d.Basis
	if !d.Interactive || d.At.IsZero() || !text(d.Approver) || !text(d.Reason) || d.Hash != d.sum() ||
		b.StableID != id || b.Catalog < 1 || b.Route != Route || b.Rules == "" || b.Profile == "" ||
		!digest.MatchString(d.Scope) || !digest.MatchString(b.Source) || !digest.MatchString(b.Target) ||
		!digest.MatchString(b.Context) || !digest.MatchString(b.Sandbox) {
		return false
	}
	switch d.Kind {
	case Behavior:
		return caseName.MatchString(d.Item) && digest.MatchString(d.Report) && digest.MatchString(b.Disposition) && digest.MatchString(b.Suite) && digest.MatchString(b.Twin)
	case Testing:
		return caseName.MatchString(d.Item) && d.Report == "" && digest.MatchString(b.Disposition) && digest.MatchString(b.Suite) && digest.MatchString(b.Twin)
	case CompiledOnly:
		return d.Item == Untested && d.Report == "" && b.Suite == ""
	}
	return false
}

func Decode(data []byte, id string) (File, error) {
	f := File{FormatVersion: ConsentVersion, StableID: id, Items: []Decision{}}
	if data == nil {
		return f, nil
	}
	if artifact.Decode(data, &f) != nil || f.FormatVersion != ConsentVersion || f.StableID != id || f.Items == nil {
		return File{}, artifact.ErrInvalid
	}
	keys := map[[2]string]bool{}
	for _, d := range f.Items {
		k := [2]string{d.Kind, d.Item}
		if !d.valid(id) || keys[k] {
			return File{}, artifact.ErrInvalid
		}
		keys[k] = true
	}
	return f, nil
}

// Confirm records one already confirmed item, never a bulk or implicit grant.
func (f File) Confirm(q Request, approver, reason string, at time.Time) ([]byte, error) {
	d := Decision{Request: q, Approver: approver, Reason: reason, At: at.UTC().Truncate(time.Second), Interactive: true}
	d.Hash = d.sum()
	if !d.valid(f.StableID) || d.Basis.Catalog != CatalogVersion {
		return nil, artifact.ErrInvalid
	}
	f.Items = slices.DeleteFunc(slices.Clone(f.Items), func(old Decision) bool { return old.Kind == d.Kind && old.Item == d.Item })
	f.Items = append(f.Items, d)
	data, err := json.MarshalIndent(f, "", "  ")
	return append(data, '\n'), err
}

func (f File) Approved(b Basis, kind, item, scope string) (string, bool) {
	if b.Catalog != CatalogVersion || f.StableID != b.StableID || f.FormatVersion != ConsentVersion {
		return "", false
	}
	for _, d := range f.Items {
		if d.Kind == kind && d.Item == item && d.Scope == scope && d.Basis == b && d.valid(f.StableID) {
			return d.Hash, true
		}
	}
	return "", false
}

func (p TestPlan) Hash() string { h, _ := artifact.Hash(p); return h }

// Pending includes every manual triage reason without its own tested plan.
// A generic justification, or an approval of another risk, is insufficient.
func (f File) Pending(b Basis, p Plan, risks []string) []string {
	var missing []string
	for _, risk := range risks {
		item, ok := p.ForRisk(risk)
		_, accepted := f.Approved(b, Testing, risk, item.Hash())
		if !ok || !accepted {
			missing = append(missing, risk)
		}
	}
	return missing
}
