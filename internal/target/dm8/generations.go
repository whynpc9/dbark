//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
)

// READY is an untouched stage. Once LOADING is committed, losing the
// process requires a new generation, even if no batch is visible yet.
func (m *migration) BeginWhole(ctx context.Context, dir string, p plan.Plan, sealed capture.Manifest, o plan.Entry, g load.Generation, freeze func() error) (plan.Entry, load.Generation, error) {
	var empty plan.Entry
	if err := m.Quiescent(ctx); err != nil {
		return empty, g, err
	}
	i := slices.Index(m.binding.Tables, g)
	if i < 0 || o.Direct == nil || g.TableID != o.StableID {
		return empty, g, artifact.ErrInvalid
	}
	r, err := m.wholeState(ctx, p, sealed, o, g, sealed.Tables[i], false)
	if err != nil {
		return empty, g, err
	}
	if err := freeze(); err != nil {
		return empty, g, err
	}
	switch r.state {
	case "READY":
	case "LOADING":
		if g.Number >= math.MaxInt32 {
			return empty, g, capture.ErrLimit
		}
		d, err := m.stageCreation(p, sealed, o, g.Number+1)
		if err != nil {
			return empty, g, err
		}
		// Neither the new placeholder nor its eventual staging name can
		// predate this intent. Never adopt an unrelated existing table.
		if _, state, err := m.locate(ctx, d, 0, false, func(string, int64) error { return nil }); err != nil || state != absent {
			return empty, g, errors.Join(artifact.ErrInvalid, err)
		}
		if err := m.startRotation(ctx, g, d); err != nil {
			return empty, g, err
		}
		generationCheckpoint("after_rotation_intent")
		if err := m.finishRotation(ctx, dir, p, sealed, o, i, g, freeze); err != nil {
			return empty, g, err
		}
		g = m.binding.Tables[i]
	default:
		return empty, g, artifact.ErrInvalid
	}
	stage := m.stage(o, g.Number)
	step := initialStep{entry: o, creation: creation{kind: "TABLE"}}
	if err := m.confirmInitial(ctx, step, map[string]string{o.StableID: stage.PhysicalName()}, sealed, g.PhysicalID, nil); err != nil {
		return empty, g, err
	}
	if err := m.Check(ctx); err != nil {
		return empty, g, err
	}
	if err := freeze(); err != nil {
		return empty, g, err
	}
	if err := exactlyOne(m.control.ExecContext(ctx, `UPDATE TABLE_GENERATIONS SET LOAD_STATE='LOADING'
		WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND PHYSICAL_ID=? AND LOAD_STATE='READY'
		AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE JOB_STATE='LOADING' AND `+ownerWhere+")",
		append([]any{m.owner.RunID, g.TableID, g.Number, g.PhysicalID}, ownerArgs(m.owner)...)...)); err != nil {
		return empty, g, errors.Join(load.ErrUnknown, err)
	}
	return stage, g, nil
}

func (m *migration) startRotation(ctx context.Context, old load.Generation, d creation) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE TABLE_GENERATIONS SET LOAD_STATE='RETIRING'
		WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND PHYSICAL_ID=? AND LOAD_STATE='LOADING'
		AND NOT EXISTS (SELECT 1 FROM TABLE_RECEIPTS WHERE RUN_ID=? AND TABLE_ID=?)
		AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE JOB_STATE='LOADING' AND `+ownerWhere+")",
		append([]any{m.owner.RunID, old.TableID, old.Number, old.PhysicalID, m.owner.RunID, old.TableID}, ownerArgs(m.owner)...)...)); err != nil {
		return err
	}
	if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO DDL_STEPS (RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE)
		VALUES (?,?,?,'INTENT')`, m.owner.RunID, d.id, d.hash)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

// The journal can lead the activation transaction by exactly one stage.
// Resume only that rotation, never derive authority from an unbound ID.
func (m *migration) recoverRotation(ctx context.Context, dir string, p plan.Plan, sealed capture.Manifest, freeze func() error) error {
	var old load.Generation
	var count int
	err := m.control.QueryRowContext(ctx, `SELECT TABLE_ID,GENERATION_NO,PHYSICAL_ID,COUNT(*) OVER()
		FROM TABLE_GENERATIONS WHERE RUN_ID=? AND LOAD_STATE='RETIRING'`, m.owner.RunID).
		Scan(&old.TableID, &old.Number, &old.PhysicalID, &count)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	i := slices.IndexFunc(m.binding.Tables, func(g load.Generation) bool { return g.TableID == old.TableID })
	if count != 1 || i < 0 {
		return artifact.ErrInvalid
	}
	mostRecent := m.binding.Tables[i]
	if mostRecent != old && (mostRecent.Number != old.Number+1 || len(m.binding.Retired) == 0 || m.binding.Retired[len(m.binding.Retired)-1] != old) {
		return artifact.ErrInvalid
	}
	return m.finishRotation(ctx, dir, p, sealed, p.Tables()[i], i, old, freeze)
}

func (m *migration) finishRotation(ctx context.Context, dir string, p plan.Plan, sealed capture.Manifest, o plan.Entry, i int, old load.Generation, freeze func() error) error {
	if o.Direct == nil || o.StableID != old.TableID || old.Number >= math.MaxInt32 {
		return artifact.ErrInvalid
	}
	if err := m.Quiescent(ctx); err != nil {
		return err
	}
	// A pending rotation may need DDL before the regular scope check.
	if p.Prerequisites != nil {
		if _, err := m.inspectPrograms(ctx, p); err != nil {
			return err
		}
	}
	r, err := m.wholeState(ctx, p, sealed, o, old, sealed.Tables[i], false)
	if err != nil || r.state != "RETIRING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	id, err := m.confirmTable(ctx, withoutPendingKeys(r.entry, nil))
	if err != nil || id != old.PhysicalID {
		return errors.Join(artifact.ErrInvalid, err)
	}
	next := load.Generation{TableID: old.TableID, Number: old.Number + 1}
	d, err := m.stageCreation(p, sealed, o, next.Number)
	if err != nil {
		return err
	}
	var physical sql.NullInt64
	err = m.control.QueryRowContext(ctx, `SELECT PHYSICAL_ID FROM DDL_STEPS WHERE RUN_ID=?
		AND STEP_ID=? AND EXPECTED_HASH=? AND STEP_STATE='INTENT'`, m.owner.RunID, d.id, d.hash).Scan(&physical)
	if err != nil || physical.Valid && physical.Int64 <= 0 || m.binding.Tables[i] != old && physical.Int64 != m.binding.Tables[i].PhysicalID {
		return errors.Join(artifact.ErrInvalid, err)
	}
	anchor := func(id int64) error {
		return exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET PHYSICAL_ID=?
			WHERE RUN_ID=? AND STEP_ID=? AND EXPECTED_HASH=? AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL`,
			id, m.owner.RunID, d.id, d.hash))
	}
	confirm := func(name string, id int64) error {
		return m.confirmInitial(ctx, initialStep{creation: d, entry: o}, map[string]string{o.StableID: name}, sealed, id, nil)
	}
	next.PhysicalID, err = m.publish(ctx, d, physical.Int64, false, confirm, anchor, freeze)
	if err != nil {
		return err
	}
	generationCheckpoint("after_replacement_create")
	if err := m.Check(ctx); err != nil {
		return err
	}
	if m.binding.Tables[i] == old {
		nextBinding, err := m.binding.ReplaceGeneration(dir, old, next)
		if err != nil {
			return err
		}
		m.binding = nextBinding
	}
	if m.binding.Tables[i] != next {
		return artifact.ErrInvalid
	}
	generationCheckpoint("after_replacement_binding")
	if err := freeze(); err != nil {
		return err
	}
	return m.activateReplacement(ctx, o, old, next, d)
}

func (m *migration) activateReplacement(ctx context.Context, o plan.Entry, old, next load.Generation, d creation) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	run := m.owner.RunID
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE TABLE_GENERATIONS SET LOAD_STATE='RETIRED'
		WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND PHYSICAL_ID=? AND LOAD_STATE='RETIRING'
		AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE JOB_STATE='LOADING' AND `+ownerWhere+")",
		append([]any{run, old.TableID, old.Number, old.PhysicalID}, ownerArgs(m.owner)...)...)); err != nil {
		return err
	}
	if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO TABLE_GENERATIONS
		(RUN_ID,TABLE_ID,GENERATION_NO,PHYSICAL_ID,SHAPE_HASH,LOAD_STATE) VALUES (?,?,?,?,?,'READY')`,
		run, o.StableID, next.Number, next.PhysicalID, o.Fingerprint)); err != nil {
		return err
	}
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='EXPECTED'
		WHERE RUN_ID=? AND STEP_ID=? AND EXPECTED_HASH=? AND PHYSICAL_ID=? AND STEP_STATE='INTENT'`,
		run, d.id, d.hash, next.PhysicalID)); err != nil {
		return err
	}
	rebind := func(id, before, after string) error {
		return exactlyOne(tx.ExecContext(ctx, `UPDATE DDL_STEPS SET PHYSICAL_ID=?,EXPECTED_HASH=?
			WHERE RUN_ID=? AND STEP_ID=? AND PHYSICAL_ID=? AND EXPECTED_HASH=? AND STEP_STATE='PENDING'`,
			next.PhysicalID, after, run, id, old.PhysicalID, before))
	}
	pub := m.publication(o, old)
	if err := rebind(pub.id, pub.hash, m.publication(o, next).hash); err != nil {
		return err
	}
	if o.Counter != nil {
		if err := rebind(o.GeneratorStep(), m.generatorHash(o, old.PhysicalID), m.generatorHash(o, next.PhysicalID)); err != nil {
			return err
		}
	}
	steps, err := o.StructureSteps()
	if err != nil {
		return err
	}
	for _, step := range steps {
		hash := artifact.SHA256([]byte(step.SQL))
		if !step.Deferred {
			return artifact.ErrInvalid
		}
		if err := rebind(step.ID, hash, hash); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}
