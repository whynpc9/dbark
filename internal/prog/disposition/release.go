package disposition

import (
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
)

// Conditions are the additional inputs for the release approver. Neither
// route authorizes deployment. The release gate still needs its own current
// approval, bundle, DDL coordination and post-deployment readback.
type Conditions struct {
	Catalog     int      `json:"catalog_version"`
	Mode        string   `json:"verification_mode"`
	Warning     string   `json:"warning,omitempty"`
	Differences []string `json:"approved_difference_ids"`
	Decisions   []string `json:"item_approval_hashes"`
}

const Tested = "tested"

// ForTest returns only the decisions for this version of this proposal.
// The caller additionally checks that every exception was measured again.
func (f File) ForTest(b Basis, p Plan, risks []string) (Conditions, error) {
	if b.Catalog != CatalogVersion || b.Route != Route || !p.SQL() || b.Suite == "" || b.Twin == "" || len(f.Pending(b, p, risks)) != 0 {
		return Conditions{}, artifact.ErrInvalid
	}
	g := Conditions{Catalog: CatalogVersion, Mode: Tested, Differences: []string{}, Decisions: []string{}}
	for _, item := range p.Testing {
		sum, ok := f.Approved(b, Testing, item.Risk, item.Hash())
		if !ok || !slices.Contains(risks, item.Risk) {
			return Conditions{}, artifact.ErrInvalid
		}
		g.Decisions = append(g.Decisions, sum)
	}
	for _, d := range p.Differences {
		sum, ok := f.Approved(b, Behavior, d.Case, d.Hash)
		if !ok {
			return Conditions{}, artifact.ErrInvalid
		}
		g.Decisions = append(g.Decisions, sum)
		g.Differences = append(g.Differences, d.ID)
	}
	slices.Sort(g.Differences)
	g.Differences = slices.Compact(g.Differences)
	slices.Sort(g.Decisions)
	return g, nil
}

// ForCompile never falls back from a failed test. It requires an explicit
// opt-in, no proposed exceptions and the exact untested compile report.
func (f File) ForCompile(b Basis, p Plan, scope string) (Conditions, error) {
	if b.Suite != "" || !p.SQL() || len(p.Differences) != 0 || len(p.Testing) != 0 {
		return Conditions{}, artifact.ErrInvalid
	}
	hash, ok := f.Approved(b, CompiledOnly, Untested, scope)
	if !ok {
		return Conditions{}, artifact.ErrInvalid
	}
	return Conditions{Catalog: CatalogVersion, Mode: CompiledOnly, Warning: Untested, Differences: []string{}, Decisions: []string{hash}}, nil
}

// Valid checks the public decision projection. The release gate additionally
// recomputes every digest against the original scoped decisions and evidence.
func (g Conditions) Valid() bool {
	if g.Catalog != CatalogVersion || g.Differences == nil || g.Decisions == nil ||
		len(g.Differences) > len(g.Decisions) {
		return false
	}
	for i, id := range g.Differences {
		if !Known(id) && id != Novel || i > 0 && g.Differences[i-1] >= id {
			return false
		}
	}
	for i, hash := range g.Decisions {
		if !digest.MatchString(hash) || i > 0 && g.Decisions[i-1] >= hash {
			return false
		}
	}
	switch g.Mode {
	case Tested:
		return g.Warning == ""
	case CompiledOnly:
		return g.Warning == Untested && len(g.Decisions) == 1 && len(g.Differences) == 0
	}
	return false
}
