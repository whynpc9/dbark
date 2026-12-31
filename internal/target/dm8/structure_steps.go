//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/structure"
)

func withoutPendingKeys(o plan.Entry, installed map[string]bool) plan.Entry {
	if o.Layout != nil {
		l := *o.Layout
		l.Items = slices.DeleteFunc(slices.Clone(l.Items), func(it plan.Item) bool {
			return it.Rule.Kind == structure.Foreign && !installed[it.ID]
		})
		o.Layout = &l
	}
	return o
}

type stepState struct {
	plan.StructureStep
	state   string
	present bool
}

// An INTENT may have committed implicitly before the controller received
// the response. Presence selects which shape to check, never proof by name.
func (m *migration) readSteps(ctx context.Context, o plan.Entry, g load.Generation, final bool) ([]stepState, error) {
	steps, err := o.StructureSteps()
	if err != nil {
		return nil, err
	}
	var states []stepState
	for _, s := range steps {
		var run, step, state, hash string
		var physical int64
		var count int
		err := m.control.QueryRowContext(ctx, `SELECT RUN_ID,STEP_ID,STEP_STATE,EXPECTED_HASH,PHYSICAL_ID,
			(SELECT COUNT(*) FROM USER_CONSTRAINTS WHERE TABLE_NAME=? AND CONSTRAINT_NAME=? AND CONSTRAINT_TYPE='R')
			FROM DDL_STEPS WHERE RUN_ID=? AND STEP_ID=?`, o.PhysicalName(), s.Name, m.owner.RunID, s.ID).
			Scan(&run, &step, &state, &hash, &physical, &count)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, artifact.ErrInvalid
		}
		if err != nil {
			return nil, err
		}
		if run != m.owner.RunID || step != s.ID || hash != artifact.SHA256([]byte(s.SQL)) || physical != g.PhysicalID ||
			(!s.Deferred || final) && state != "EXPECTED" ||
			s.Deferred && (state == "PENDING" && count != 0 || state == "EXPECTED" && count != 1) ||
			state != "PENDING" && state != "INTENT" && state != "EXPECTED" {
			return nil, artifact.ErrInvalid
		}
		states = append(states, stepState{s, state, count == 1})
	}
	return states, nil
}

func (m *migration) reconcileSteps(ctx context.Context, o plan.Entry, g load.Generation, final bool) ([]stepState, error) {
	states, err := m.readSteps(ctx, o, g, final)
	if err != nil {
		return nil, err
	}
	installed := map[string]bool{}
	for _, s := range states {
		if s.present {
			installed[s.ID] = true
		}
	}
	id, err := m.confirmTable(ctx, withoutPendingKeys(o, installed))
	if err != nil || id != g.PhysicalID {
		return nil, errors.Join(artifact.ErrInvalid, err)
	}
	return states, nil
}

func (m *migration) advanceStep(ctx context.Context, g load.Generation, s stepState, next string) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	err := exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE=? WHERE RUN_ID=? AND STEP_ID=?
		AND STEP_STATE=? AND EXPECTED_HASH=? AND PHYSICAL_ID=?
		AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE OWNER_RUN_ID=? AND PLAN_HASH=? AND JOB_STATE='LOADING')
		AND NOT EXISTS (SELECT 1 FROM TABLE_GENERATIONS WHERE LOAD_STATE<>'DATA_LOADED')`,
		next, m.owner.RunID, s.ID, s.state, artifact.SHA256([]byte(s.SQL)), g.PhysicalID, m.owner.RunID, m.owner.PlanHash))
	if err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

// Called only after all sealed table receipts exist. Adding a validated FK
// now supports cycles without disabling integrity during data transfer.
func (m *migration) Finalize(ctx context.Context, o plan.Entry, g load.Generation) error {
	if o.Layout == nil || len(o.Layout.Items) == 0 {
		return nil
	}
	if err := m.Check(ctx); err != nil {
		return err
	}
	states, err := m.reconcileSteps(ctx, o, g, false)
	if err != nil {
		return err
	}
	for i, s := range states {
		if !s.Deferred || s.state == "EXPECTED" {
			continue
		}
		if s.state == "PENDING" {
			if err := m.advanceStep(ctx, g, s, "INTENT"); err != nil {
				return err
			}
			s.state = "INTENT"
		}
		if !s.present {
			if err := m.Check(ctx); err != nil {
				return err
			}
			if _, err := m.control.ExecContext(ctx, strings.TrimSuffix(s.SQL, ";\n")); err != nil {
				return errors.Join(load.ErrUnknown, err)
			}
			observed, err := m.reconcileSteps(ctx, o, g, false)
			if err != nil || !observed[i].present {
				return errors.Join(load.ErrUnknown, err)
			}
		}
		if err := m.advanceStep(ctx, g, s, "EXPECTED"); err != nil {
			return err
		}
	}
	return nil
}
