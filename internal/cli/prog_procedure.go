package cli

import (
	"context"
	"maps"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// A diagnosis must never replace physical dependencies or write evidence.
// Only the full test, holding both locks, is allowed to rebuild them.
type procedureFixtures struct {
	difftest.Side
	registry *sandbox.Registry
	box      sandbox.Target
	job      sandbox.Job
	compiled *sandbox.Report
}

func (p *procedureFixtures) Run(ctx context.Context, c difftest.Call) (difftest.Outcome, error) {
	out, err := p.Side.Run(ctx, c)
	if err != nil || len(out.Results) != 1 {
		return out, err
	}
	e := out.Results[0].Procedure
	if e == nil || e.Transaction != difftest.Committed && slices.Equal(e.Before, e.Durable) {
		return out, nil
	}
	r, err := p.registry.Rebuild(ctx, p.box, p.job)
	if err != nil {
		return out, err
	}
	p.compiled = &r
	e.Isolation = difftest.Rebuild
	return out, nil
}

// Allow exactly the registered physical table identities to change. Re-read
// the workspace as well as the registry before recording the new binding.
func (p *procedureFixtures) bind(s *subject) error {
	if p.compiled == nil {
		return nil
	}
	before := maps.Clone(s.inputs)
	if err := s.refresh(); err != nil {
		return err
	}
	before[workspace.InDependencies] = s.inputs[workspace.InDependencies]
	before[workspace.InTestDependencies] = s.inputs[workspace.InTestDependencies]
	if before[workspace.InDependencies] == "" || before[workspace.InTestDependencies] == "" || !maps.Equal(before, s.inputs) || p.compiled.TargetSHA256 != s.inputs[workspace.InTarget] || !p.compiled.Passed() {
		return artifact.ErrInvalid
	}
	p.compiled.Inputs = s.inputs
	return s.space.Record("compile", true, s.inputs, p.compiled)
}
