//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/structure"
)

func deferredMember(o plan.Entry, kind string) bool {
	return kind == structure.Foreign || o.Direct != nil && (kind == structure.Unique || kind == structure.Check || kind == structure.Index)
}

func (m *migration) memberCreation(o plan.Entry, s plan.StructureStep) (creation, error) {
	kind := "CONSTRAINT"
	if s.Index {
		kind = "INDEX"
	}
	return m.objectCreation(kind, s.Name, s.ID, s.SQL, o.TargetName)
}

func withoutPendingKeys(o plan.Entry, installed map[string]string) plan.Entry {
	if o.Layout != nil {
		l := *o.Layout
		l.Items = slices.DeleteFunc(slices.Clone(l.Items), func(it plan.Item) bool {
			return deferredMember(o, it.Rule.Kind) && installed[it.ID] == ""
		})
		for i, it := range l.Items {
			if deferredMember(o, it.Rule.Kind) {
				l.Items[i].Name = installed[it.ID]
			}
		}
		o.Layout = &l
	}
	return o
}

type stepState struct {
	plan.StructureStep
	state, actual string
	physical      int64 // unchanged ledger value for the conditional update
	memberID      int64 // separate identity used to locate and publish a deferred member
}

func installedIndexes(steps []stepState) int {
	n := 0
	for _, s := range steps {
		if s.Index && s.actual != "" {
			n++
		}
	}
	return n
}

func (m *migration) memberID(ctx context.Context, o plan.Entry, g load.Generation, s stepState) (int64, error) {
	if s.physical != g.PhysicalID {
		return s.physical, nil
	}
	if !m.legacySteps || !s.Foreign || s.state != "INTENT" {
		return 0, nil
	}
	// v1 added the approved name directly and recorded only the table ID.
	// Pin a candidate for both locate and publish. Before advancing the
	// ledger, confirmKeys must match the table ID and the full definition.
	var id int64
	err := m.control.QueryRowContext(ctx, `SELECT O.OBJECT_ID FROM USER_OBJECTS O
		JOIN USER_CONSTRAINTS C ON C.CONSTRAINT_NAME=O.OBJECT_NAME
		WHERE O.OBJECT_TYPE='CONSTRAINT' AND C.CONSTRAINT_TYPE='R'
		AND C.TABLE_NAME=? AND C.CONSTRAINT_NAME=?`, o.PhysicalName(), s.Name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	return id, nil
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
		var run, step, hash string
		r := stepState{StructureStep: s}
		err := m.control.QueryRowContext(ctx, `SELECT RUN_ID,STEP_ID,STEP_STATE,EXPECTED_HASH,PHYSICAL_ID
			FROM DDL_STEPS WHERE RUN_ID=? AND STEP_ID=?`, m.owner.RunID, s.ID).
			Scan(&run, &step, &r.state, &hash, &r.physical)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, artifact.ErrInvalid
		}
		if err != nil {
			return nil, err
		}
		if run != m.owner.RunID || step != s.ID || hash != artifact.SHA256([]byte(s.SQL)) || r.physical <= 0 ||
			(!s.Deferred || final) && r.state != "EXPECTED" ||
			r.state != "PENDING" && r.state != "INTENT" && r.state != "EXPECTED" {
			return nil, artifact.ErrInvalid
		}
		if !s.Deferred || m.legacySteps && r.state == "EXPECTED" && r.physical == g.PhysicalID {
			// v1 recorded the parent ID. The full table check independently
			// validates the exact index or key definition in either version.
			if m.legacySteps {
				if r.physical != g.PhysicalID {
					return nil, artifact.ErrInvalid
				}
			} else {
				var n int
				err := m.control.QueryRowContext(ctx, `SELECT COUNT(*) FROM USER_OBJECTS
					WHERE OBJECT_TYPE='INDEX' AND OBJECT_NAME=? AND OBJECT_ID=? AND STATUS='VALID'`, s.Name, r.physical).Scan(&n)
				if err != nil {
					return nil, err
				}
				if n != 1 {
					return nil, artifact.ErrInvalid
				}
			}
			r.actual = s.Name
		} else {
			d, err := m.memberCreation(o, s)
			if err != nil {
				return nil, err
			}
			r.memberID, err = m.memberID(ctx, o, g, r)
			if err != nil {
				return nil, err
			}
			found, state, err := m.locate(ctx, d, r.memberID, r.state == "EXPECTED", func(string, int64) error { return nil })
			if err != nil {
				return nil, err
			}
			if r.state == "PENDING" && (state != absent || r.memberID != 0) {
				return nil, artifact.ErrInvalid
			}
			r.actual = found.name
		}
		states = append(states, r)
	}
	return states, nil
}

func (m *migration) reconcileSteps(ctx context.Context, o plan.Entry, g load.Generation, final bool) ([]stepState, error) {
	states, err := m.readSteps(ctx, o, g, final)
	if err != nil {
		return nil, err
	}
	if err := m.confirmKeys(ctx, o, g, states); err != nil {
		return nil, err
	}
	return states, nil
}

func (m *migration) confirmKeys(ctx context.Context, o plan.Entry, g load.Generation, states []stepState) error {
	installed := map[string]string{}
	for _, s := range states {
		installed[s.ID] = s.actual
	}
	id, err := m.confirmTable(ctx, withoutPendingKeys(o, installed))
	if err != nil || id != g.PhysicalID {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return nil
}

func (m *migration) advanceStep(ctx context.Context, s *stepState, next string, physical int64) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	args := []any{next, physical, m.owner.RunID, s.ID, s.state, artifact.SHA256([]byte(s.SQL)), s.physical}
	args = append(args, ownerArgs(m.owner)...)
	err := exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE=?,PHYSICAL_ID=? WHERE RUN_ID=? AND STEP_ID=?
		AND STEP_STATE=? AND EXPECTED_HASH=? AND PHYSICAL_ID=?
		AND NOT EXISTS (SELECT 1 FROM TABLE_GENERATIONS WHERE LOAD_STATE NOT IN ('DATA_LOADED','RETIRED'))
		AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE JOB_STATE='LOADING' AND `+ownerWhere+")", args...))
	if err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	s.state, s.physical = next, physical
	return nil
}

// Called only after all sealed table receipts exist. Adding a validated FK
// now supports cycles without disabling integrity during data transfer.
func (m *migration) Finalize(ctx context.Context, o plan.Entry, g load.Generation, foreign bool, freeze func() error) error {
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
	for i := range states {
		s := &states[i]
		if !s.Deferred || s.Foreign != foreign || s.state == "EXPECTED" {
			continue
		}
		if s.state == "PENDING" {
			if err := m.advanceStep(ctx, s, "INTENT", g.PhysicalID); err != nil {
				return err
			}
		}
		d, err := m.memberCreation(o, s.StructureStep)
		if err != nil {
			return err
		}
		anchor := func(id int64) error { return m.advanceStep(ctx, s, "INTENT", id) }
		confirm := func(name string, id int64) error {
			s.actual = name
			return m.confirmKeys(ctx, o, g, states)
		}
		id, err := m.publish(ctx, d, s.memberID, false, confirm, anchor, freeze)
		if err != nil {
			return err
		}
		if err := m.advanceStep(ctx, s, "EXPECTED", id); err != nil {
			return err
		}
	}
	return nil
}
