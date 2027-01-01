//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/verify"
)

// Compile every definition and its transitive dependencies before admitting
// the first writer. CTEs leave no private views tied to a replaceable stage.
func (m *migration) precompileViews(ctx context.Context, p plan.Plan) error {
	views := p.Views()
	if len(views) == 0 {
		return nil
	}
	// A new controller can resume PREPARING with changed privileges.
	if err := m.requireCreation(ctx, "VIEW", load.ErrViewPrivilege); err != nil {
		return err
	}
	names := map[string]string{}
	for _, o := range p.Tables() {
		if o.Direct != nil {
			names[o.StableID] = m.stage(o, 1).PhysicalName()
		}
	}
	clauses := make([]string, len(views))
	for i, o := range views {
		if err := m.Check(ctx); err != nil {
			return err
		}
		body, err := p.ViewSelect(o, names)
		if err != nil {
			return err
		}
		name := fmt.Sprintf("DBK_PREVIEW_%d", i)
		names[o.StableID] = name
		clauses[i] = quoteColumn(name) + o.ViewColumns() + " AS (" + body + ")"
		need := map[string]bool{o.StableID: true}
		for j := i; j >= 0; j-- {
			if need[views[j].StableID] {
				for _, id := range views[j].Conversion.Dependencies {
					need[id] = true
				}
			}
		}
		var selected []string
		for j := 0; j <= i; j++ {
			if need[views[j].StableID] {
				selected = append(selected, clauses[j])
			}
		}
		query := "WITH " + strings.Join(selected, ", ") + " SELECT * FROM " + quoteColumn(name) + " WHERE 1=0"
		if len(query) > 64<<10 {
			return errors.Join(load.ErrViewPreflight, fmt.Errorf("view %s exceeds the tested statement budget", o.StableID))
		}
		rows, err := m.control.QueryContext(ctx, query)
		if err != nil {
			return errors.Join(load.ErrViewPreflight, err)
		}
		cols, err := rows.Columns()
		extra := rows.Next()
		err = errors.Join(err, rows.Close(), rows.Err())
		if err != nil || extra || len(cols) != len(o.Columns) {
			return errors.Join(load.ErrViewPreflight, err)
		}
		for j, col := range cols {
			if col != o.Names.Columns[j].Name {
				return load.ErrViewPreflight
			}
		}
	}
	return nil
}

type viewStep struct {
	state, hash string
	physical    sql.NullInt64
}

func (m *migration) viewStep(ctx context.Context, o plan.Entry) (viewStep, error) {
	var s viewStep
	err := m.control.QueryRowContext(ctx, `SELECT STEP_STATE,EXPECTED_HASH,PHYSICAL_ID FROM DDL_STEPS
  WHERE RUN_ID=? AND STEP_ID=?`, m.owner.RunID, o.StableID).Scan(&s.state, &s.hash, &s.physical)
	if errors.Is(err, sql.ErrNoRows) {
		return s, artifact.ErrInvalid
	}
	if err != nil {
		return s, err
	}
	switch s.state {
	case "PENDING", "INTENT":
		if s.physical.Valid || s.hash != o.Conversion.SelectHash {
			return s, artifact.ErrInvalid
		}
	case "EXPECTED":
		if !s.physical.Valid || s.physical.Int64 <= 0 {
			return s, artifact.ErrInvalid
		}
	default:
		return s, artifact.ErrInvalid
	}
	return s, nil
}

// The native profile cannot rename a view. Never adopt an existing final
// name on an interrupted CREATE. Only the creator can bind its physical ID
// and catalog fingerprint to the authorized step. A lost final receipt can
// be recovered by rereading EXPECTED and matching the complete observation.
func (m *migration) FinalizeViews(ctx context.Context, p plan.Plan, freeze func() error) error {
	for _, o := range p.Views() {
		if err := freeze(); err != nil {
			return err
		}
		if err := m.Check(ctx); err != nil {
			return err
		}
		step, err := m.viewStep(ctx, o)
		if err != nil {
			return err
		}
		if step.state == "EXPECTED" {
			observed, err := m.inspectView(ctx, p, o)
			if err != nil {
				return err
			}
			if !step.matches(observed) {
				return artifact.ErrInvalid
			}
			continue
		}
		ddl, err := p.CreateView(o)
		if err != nil {
			return err
		}
		if step.state == "PENDING" {
			if err := exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='INTENT'
    WHERE RUN_ID=? AND STEP_ID=? AND EXPECTED_HASH=? AND STEP_STATE='PENDING' AND PHYSICAL_ID IS NULL`,
				m.owner.RunID, o.StableID, step.hash)); err != nil {
				return errors.Join(load.ErrUnknown, err)
			}
		}
		generationCheckpoint("before_view_create")
		if err := m.Check(ctx); err != nil {
			return err
		}
		if err := freeze(); err != nil {
			return err
		}
		if _, err := m.control.ExecContext(ctx, strings.TrimSuffix(ddl, ";\n")); err != nil {
			return errors.Join(load.ErrUnknown, err)
		}
		generationCheckpoint("after_view_create")
		observed, err := m.inspectView(ctx, p, o)
		if err != nil || !observed.Matches {
			return errors.Join(load.ErrUnknown, err)
		}
		if err := exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='EXPECTED',EXPECTED_HASH=?,PHYSICAL_ID=?
   WHERE RUN_ID=? AND STEP_ID=? AND EXPECTED_HASH=? AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL`,
			observed.Fingerprint, observed.PhysicalID, m.owner.RunID, o.StableID, step.hash)); err != nil {
			return errors.Join(load.ErrUnknown, err)
		}
		generationCheckpoint("after_view_publish")
	}
	return m.Check(ctx)
}

func (s viewStep) matches(observed verify.ViewShape) bool {
	return s.state == "EXPECTED" && observed.Matches && observed.PhysicalID == s.physical.Int64 && observed.Fingerprint == s.hash
}

// Recovery admits only a prefix of the approved schedule. During verify a
// changed object is a reportable failure, never a reason to run its SELECT.
func (m *migration) viewInventory(ctx context.Context, p plan.Plan, loaded, verifying bool) ([]verify.ViewShape, error) {
	var result []verify.ViewShape
	pending := false
	for _, o := range p.Views() {
		step, err := m.viewStep(ctx, o)
		if err != nil {
			return nil, err
		}
		shape := verify.ViewShape{ID: o.StableID}
		if step.state == "EXPECTED" {
			if pending {
				return nil, artifact.ErrInvalid
			}
			shape, err = m.inspectView(ctx, p, o)
			if err != nil {
				return nil, err
			}
			shape.Matches = step.matches(shape)
			if !shape.Matches && !verifying {
				return nil, artifact.ErrInvalid
			}
		} else {
			if loaded || pending && step.state != "PENDING" {
				return nil, artifact.ErrInvalid
			}
			pending = true
		}
		result = append(result, shape)
	}
	return result, nil
}
