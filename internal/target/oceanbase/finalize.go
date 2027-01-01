//go:build oceanbase

package oceanbase

import (
	"context"
	"errors"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
)

func (m *migration) bound(ctx context.Context, q reader, b load.Binding, p plan.Plan, sealed capture.Manifest) (schema, string, error) {
	if !m.accepts(b.Identity) || b.Preparing || len(b.Retired) > 0 || p.PlanHash != b.PlanHash || len(p.Tables()) != len(b.Tables) {
		return nil, "", artifact.ErrInvalid
	}
	s, err := m.catalog(ctx, q)
	if err != nil || s.controls() != b.ControlHash {
		return nil, "", errors.Join(artifact.ErrInvalid, err)
	}
	status, err := m.job(ctx, q, b.Identity, b.ControlHash)
	if err != nil {
		return nil, "", err
	}
	defs, err := definitions(p, b.IdentityHash)
	if err != nil {
		return nil, "", err
	}
	proofs, err := m.proofs(ctx, q, b.RunID)
	if err != nil {
		return nil, "", err
	}
	next, err := checkSteps(s, defs, proofs, status)
	if err != nil || next < len(defs) && defs[next].parent == "" {
		return nil, "", errors.Join(artifact.ErrInvalid, err)
	}
	for i, o := range p.Tables() {
		g := b.Tables[i]
		if g.TableID != o.StableID || g.Number != 1 || g.PhysicalID != s[o.PhysicalName()].OID {
			return nil, "", artifact.ErrInvalid
		}
	}
	if err := m.book().GenerationsMatch(ctx, q, b.RunID, sealed, b.Tables); err != nil {
		return nil, "", err
	}
	return s, status, nil
}

func (m *migration) completedDDL(ctx context.Context, q reader, b load.Binding) error {
	proofs, err := m.proofs(ctx, q, b.RunID)
	if err != nil {
		return err
	}
	for _, step := range proofs {
		if step.state != "EXPECTED" {
			return artifact.ErrInvalid
		}
	}
	return nil
}

// ALTER commits independently. A restart must first find the exact
// constraint on the original table or prove absence before retrying.
func (m *migration) Finalize(ctx context.Context, o plan.Entry, g load.Generation, foreign bool, freeze func() error) error {
	if !foreign || o.Direct != nil {
		return artifact.ErrInvalid
	}
	steps, err := o.StructureSteps()
	if err != nil || len(steps) == 0 {
		return err
	}
	b := m.binding
	defs, err := definitions(m.plan, b.IdentityHash)
	if err != nil {
		return err
	}
	for _, d := range defs {
		if d.parent != o.PhysicalName() {
			continue
		}
		if err := m.Quiescent(ctx); err != nil {
			return err
		}
		s, state, err := m.bound(ctx, m.control, b, m.plan, m.sealed)
		if err != nil || state != "LOADING" || s[d.parent].OID != g.PhysicalID {
			return errors.Join(artifact.ErrInvalid, err)
		}
		if _, _, err := m.book().Check(ctx, m.control, b, m.plan, m.sealed, "DATA_LOADED"); err != nil {
			return err
		}
		proofs, err := m.proofs(ctx, m.control, b.RunID)
		if err != nil {
			return err
		}
		if proofs[d.id].state == "EXPECTED" {
			continue
		}
		if s[d.parent].Foreign[d.name] == "" {
			if err := m.ddl(ctx, d.sql, freeze); err != nil {
				return err
			}
			afterForeignDDL()
			s, state, err = m.bound(ctx, m.control, b, m.plan, m.sealed)
			if err != nil || state != "LOADING" {
				return errors.Join(artifact.ErrInvalid, err)
			}
		}
		if err := m.confirm(ctx, b.Identity, d, s, nil); err != nil {
			return err
		}
	}
	return nil
}

func (m *migration) FinalizeViews(ctx context.Context, p plan.Plan, freeze func() error) error {
	if err := freeze(); err != nil {
		return err
	}
	_, status, err := m.bound(ctx, m.control, m.binding, p, m.sealed)
	if err != nil || status != "LOADING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return m.Check(ctx)
}

func (*migration) FinalizeGenerators(context.Context, plan.Plan, capture.Manifest, []load.Generation) error {
	return artifact.ErrInvalid
}
