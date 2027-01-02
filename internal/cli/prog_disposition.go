package cli

import (
	"fmt"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func progDifferences(c *progCall) int {
	if !c.parse(0, 0) {
		return c.misuse()
	}
	v := struct {
		Route   string              `json:"route"`
		Version int                 `json:"catalog_version"`
		Entries []disposition.Entry `json:"entries"`
	}{disposition.Route, disposition.CatalogVersion, disposition.Catalog()}
	var b strings.Builder
	fmt.Fprintf(&b, "%s v%d\n", v.Route, v.Version)
	for _, e := range v.Entries {
		fmt.Fprintf(&b, "%s  %s  %s\n", e.ID, e.Topic, e.Check)
	}
	return c.emit(v, b.String(), OK)
}

func (s *subject) risks() []string {
	if s.context.Verdict == triage.ManualOnly {
		return s.context.Reasons
	}
	return nil
}

func (s *subject) proposal() (disposition.Plan, error) {
	data, err := s.space.Agent(workspace.DispositionFile)
	if err != nil {
		return disposition.Plan{}, err
	}
	if data == nil && s.inputs[workspace.InDisposition] != "" || data != nil && artifact.SHA256(data) != s.inputs[workspace.InDisposition] {
		return disposition.Plan{}, artifact.ErrInvalid
	}
	return disposition.Parse(data, s.risks())
}

func (s *subject) decisionBasis() disposition.Basis {
	in := s.inputs
	return disposition.Basis{Catalog: s.context.CatalogVersion, Route: disposition.Route, StableID: s.space.StableID,
		Source: in[workspace.InSource], Target: in[workspace.InTarget], Disposition: in[workspace.InDisposition],
		Context: in[workspace.InContext], Profile: in[workspace.InProfile], Rules: in[workspace.InTestRules], Suite: in[workspace.InTests],
		Twin: in[workspace.InTwin], Sandbox: in[workspace.InSandbox], Waivers: in[workspace.InWaivers]}
}

func (s *subject) decisions() (difftest.Review, error) {
	q := difftest.Review{Basis: s.decisionBasis(), ManualRisks: s.risks()}
	var err error
	if q.Proposal, err = s.proposal(); err != nil {
		return q, err
	}
	if !q.Proposal.SQL() || q.Basis.Catalog != disposition.CatalogVersion || s.context.Verdict == triage.ManualOnly && len(q.ManualRisks) == 0 {
		return q, artifact.ErrInvalid
	}
	raw, err := s.space.Consents()
	if err != nil {
		return q, err
	}
	q.Decisions, err = disposition.Decode(raw, s.space.StableID)
	return q, err
}

func suiteNames(s difftest.Suite) []string {
	names := make([]string, len(s.Cases))
	for i, k := range s.Cases {
		names[i] = k.Name
	}
	return names
}

// releaseConditions is the shared precondition for presenting a proposal
// and for approving it. The caller must ask for the untested path explicitly.
func (s *subject) releaseConditions(compiledOnly bool) (disposition.Conditions, error) {
	r, err := s.decisions()
	if err != nil {
		return disposition.Conditions{}, err
	}
	if compiledOnly {
		scope, ok := s.compiledOnlyScope(r.Proposal)
		if !ok {
			return disposition.Conditions{}, artifact.ErrInvalid
		}
		return r.Decisions.ForCompile(r.Basis, r.Proposal, scope)
	}
	if !s.space.State.Reached(workspace.Tested) {
		return disposition.Conditions{}, artifact.ErrInvalid
	}
	proof, err := s.testReport()
	if err != nil {
		return disposition.Conditions{}, err
	}
	return proof.Conditions(r)
}
