//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/verify"
)

func sequenceDefault(o plan.Entry, column string) *structure.SequenceName {
	if o.Layout != nil {
		for _, it := range o.Layout.Items {
			if it.Rule.Kind == structure.Default && it.Rule.Column == column {
				return it.Rule.Sequence
			}
		}
	}
	return nil
}

// The sealed capture binds the exact continuation, including an empty
// table's source allocation state. Do not persist a cleartext key in DDL_STEPS.
func (m *migration) generatorHash(o plan.Entry, physical int64) string {
	hash, _ := artifact.Hash(struct {
		Run, Plan, Capture, Step, Name string
		Counter                        *plan.Counter
		Physical                       int64
	}{m.owner.RunID, m.owner.PlanHash, m.owner.CaptureHash, o.GeneratorStep(), o.TargetName, o.Counter, physical})
	return hash
}

type generatorState struct {
	verify.Generator
	state     string
	stepValid bool
	atStart   bool
}

func (m *migration) sequence(ctx context.Context, o plan.Entry, next int64, s *generatorState) error {
	var lo, hi, step, cache, last int64
	var cycle, order, name string
	err := m.control.QueryRowContext(ctx, `SELECT O.OBJECT_ID,S.SEQUENCE_NAME,S.MIN_VALUE,S.MAX_VALUE,S.INCREMENT_BY,
		S.CYCLE_FLAG,S.ORDER_FLAG,S.CACHE_SIZE,S.LAST_NUMBER
		FROM USER_SEQUENCES S JOIN USER_OBJECTS O ON O.OBJECT_NAME=S.SEQUENCE_NAME
		WHERE O.OBJECT_TYPE='SEQUENCE' AND O.STATUS='VALID' AND S.SEQUENCE_NAME=?`, o.PhysicalName()).
		Scan(&s.PhysicalID, &name, &lo, &hi, &step, &cycle, &order, &cache, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	g := o.Counter
	s.StructureMatches = name == o.PhysicalName() && lo == g.Minimum && hi == g.Maximum && step == 1 && cycle == "N" && order == "N" && cache == 0
	s.atStart = last == g.Start
	s.ContinuationMatches = last == next
	return nil
}

func (m *migration) CreateSequence(ctx context.Context, o plan.Entry) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	if o.Kind != "sequence" || o.Counter == nil || o.Counter.Kind != "sequence" || o.Decision != plan.Auto {
		return artifact.ErrInvalid
	}
	run := m.owner.RunID
	ddl := o.SequenceDDL()
	if err := exactlyOne(m.control.ExecContext(ctx, `INSERT INTO DDL_STEPS
		(RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE) VALUES(?,?,?,'INTENT')`, run, o.StableID, artifact.SHA256([]byte(ddl)))); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	if _, err := m.control.ExecContext(ctx, strings.TrimSuffix(ddl, ";\n")); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	var live generatorState
	if err := m.sequence(ctx, o, o.Counter.Start, &live); err != nil || !live.StructureMatches || !live.atStart || live.PhysicalID <= 0 {
		return errors.Join(load.ErrUnknown, err)
	}
	err := exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='PENDING',EXPECTED_HASH=?,PHYSICAL_ID=?
		WHERE RUN_ID=? AND STEP_ID=? AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL AND EXPECTED_HASH=?`,
		m.generatorHash(o, live.PhysicalID), live.PhysicalID, run, o.StableID, artifact.SHA256([]byte(ddl))))
	if err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

// An identity is created with a seed strictly above all explicit values.
// IDENT_CURRENT returns that seed even before any implicit insert. Neither
// identity nor sequence verification probes the live application generator.
func (m *migration) identity(ctx context.Context, o plan.Entry, column string, next int64, s *generatorState) error {
	var seed, step, current int64
	var ddl string
	err := m.control.QueryRowContext(ctx, `SELECT OBJECT_ID,IDENT_SEED(?),IDENT_INCR(?),IDENT_CURRENT(?),
		DBMS_METADATA.GET_DDL('TABLE',OBJECT_NAME) FROM USER_OBJECTS
		WHERE OBJECT_TYPE='TABLE' AND OBJECT_NAME=? AND STATUS='VALID'`,
		o.TargetName, o.TargetName, o.TargetName, o.PhysicalName()).Scan(&s.PhysicalID, &seed, &step, &current, &ddl)
	if errors.Is(err, sql.ErrNoRows) || code(err) == -7019 || code(err) == -7086 {
		return nil
	}
	if err != nil {
		return err
	}
	name, ok := sqlsyntax.IdentityColumn(ddl)
	s.StructureMatches = ok && name == column && step == 1 && seed == next
	s.ContinuationMatches = current == next
	return nil
}

type generatorWork struct {
	entry, table plan.Entry
	bound        capture.Continuation
	initial      verify.Generator
	column       string
	physical     int64
}

// Rebuild the schedule from the verified plan and capture, never from
// entries found on the target. Source ordinals may have gaps.
func generatorJobs(p plan.Plan, sealed capture.Manifest, tables []load.Generation) ([]generatorWork, error) {
	entries := p.Tables()
	gens := p.Generators()
	if len(gens) != len(sealed.Generators) || len(gens) != len(sealed.Epoch.Positions) || len(tables) != len(entries) {
		return nil, artifact.ErrInvalid
	}
	byID := map[string]int{}
	for i, o := range entries {
		byID[o.StableID] = i
	}
	var jobs []generatorWork
	for i, o := range gens {
		g := o.Counter
		job := generatorWork{entry: o, bound: sealed.Generators[i], initial: verify.Generator{
			ObjectID: o.StableID, Kind: g.Kind, TableID: g.TableID, Column: g.Column, SourceCalled: sealed.Epoch.Positions[i].Called,
			Usage: sealed.Epoch.Evidence.SequenceUsage[o.StableID]}}
		if g.TableID != "" {
			n, ok := byID[g.TableID]
			if !ok || tables[n].TableID != g.TableID {
				return nil, artifact.ErrInvalid
			}
			job.table = entries[n]
			job.physical = tables[n].PhysicalID
			for _, col := range job.table.Physical().Columns {
				if col.Ordinal == g.Column {
					job.column = col.Name
				}
			}
			if job.column == "" {
				return nil, artifact.ErrInvalid
			}
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

// A generator can only be advanced on its original physical object. The
// high-water check uses all target rows, independently of chunk receipts.
func (m *migration) generatorState(ctx context.Context, w generatorWork, checkData bool) (generatorState, error) {
	o := w.entry
	s := generatorState{Generator: w.initial}
	if err := m.Check(ctx); err != nil {
		return s, err
	}
	var err error
	if o.Kind == "sequence" {
		err = m.sequence(ctx, o, w.bound.Next, &s)
	} else {
		err = m.identity(ctx, o, w.column, w.bound.Next, &s)
		s.StructureMatches = s.StructureMatches && s.PhysicalID == w.physical
	}
	if err != nil || s.PhysicalID <= 0 {
		return s, err
	}
	var run, step, hash string
	var physical sql.NullInt64
	err = m.control.QueryRowContext(ctx, `SELECT RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE,PHYSICAL_ID FROM DDL_STEPS
		WHERE RUN_ID=? AND STEP_ID=?`, m.owner.RunID, o.GeneratorStep()).Scan(&run, &step, &hash, &s.state, &physical)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.stepValid = run == m.owner.RunID && step == o.GeneratorStep() && physical.Valid && physical.Int64 == s.PhysicalID &&
		hash == m.generatorHash(o, s.PhysicalID)
	s.StepConfirmed = s.stepValid && s.state == "EXPECTED"
	if !checkData {
		return s, nil
	}
	if w.column == "" {
		s.HighWaterMatches = w.bound.Maximum == nil
		return s, nil
	}
	var high sql.NullInt64
	var physicalTable int64
	err = m.control.QueryRowContext(ctx, `SELECT OBJECT_ID,(SELECT MAX(`+quoteColumn(w.column)+`) FROM `+w.table.TargetName+`)
		FROM USER_OBJECTS WHERE OBJECT_TYPE='TABLE' AND STATUS='VALID' AND OBJECT_NAME=?`, w.table.PhysicalName()).Scan(&physicalTable, &high)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.HighWaterMatches = physicalTable == w.physical && (high.Valid == (w.bound.Maximum != nil)) &&
		(!high.Valid || high.Int64 == *w.bound.Maximum && high.Int64 < w.bound.Next)
	return s, nil
}

// An ambiguous ALTER may have committed. Only an untouched value or the
// exact sealed result is recognizable, and PENDING cannot imply execution.
func (s generatorState) resumable(loaded, final bool) bool {
	if !s.stepValid || !s.StructureMatches || loaded && !s.HighWaterMatches || !loaded && s.state != "PENDING" || final && !s.StepConfirmed {
		return false
	}
	switch s.state {
	case "PENDING":
		return s.Kind == "identity" && s.ContinuationMatches || s.Kind == "sequence" && s.atStart
	case "INTENT":
		return s.ContinuationMatches || s.Kind == "sequence" && s.atStart
	case "EXPECTED":
		return s.ContinuationMatches
	}
	return false
}

func (m *migration) checkGeneratorSteps(ctx context.Context, p plan.Plan, sealed capture.Manifest, tables []load.Generation, loaded, final bool) error {
	jobs, err := generatorJobs(p, sealed, tables)
	if err != nil {
		return err
	}
	for _, w := range jobs {
		s, err := m.generatorState(ctx, w, loaded)
		if err != nil {
			return err
		}
		if !s.resumable(loaded, final) {
			return artifact.ErrInvalid
		}
	}
	return nil
}

func (m *migration) advanceGenerator(ctx context.Context, o plan.Entry, s generatorState, next string) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	args := []any{next, m.owner.RunID, o.GeneratorStep(), s.state, s.PhysicalID, m.generatorHash(o, s.PhysicalID)}
	args = append(args, ownerArgs(m.owner)...)
	err := exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE=? WHERE RUN_ID=? AND STEP_ID=?
		AND STEP_STATE=? AND PHYSICAL_ID=? AND EXPECTED_HASH=?
		AND NOT EXISTS (SELECT 1 FROM TABLE_GENERATIONS WHERE LOAD_STATE<>'DATA_LOADED')
		AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE JOB_STATE='LOADING' AND `+ownerWhere+")", args...))
	if err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

func (m *migration) FinalizeGenerators(ctx context.Context, p plan.Plan, sealed capture.Manifest, tables []load.Generation) error {
	jobs, err := generatorJobs(p, sealed, tables)
	if err != nil {
		return err
	}
	for _, w := range jobs {
		o := w.entry
		s, err := m.generatorState(ctx, w, true)
		if err != nil {
			return err
		}
		if !s.resumable(true, false) {
			return artifact.ErrInvalid
		}
		if s.StepConfirmed {
			continue
		}
		if s.state == "PENDING" {
			if err := m.advanceGenerator(ctx, o, s, "INTENT"); err != nil {
				return err
			}
			s.state = "INTENT"
		}
		if !s.ContinuationMatches {
			if err := m.Check(ctx); err != nil {
				return err
			}
			sequenceCheckpoint(false)
			if _, err := m.control.ExecContext(ctx, fmt.Sprintf("ALTER SEQUENCE %s CURRENT VALUE %d", o.TargetName, w.bound.Next)); err != nil {
				return errors.Join(load.ErrUnknown, err)
			}
			sequenceCheckpoint(true)
			s, err = m.generatorState(ctx, w, true)
			if err != nil || !s.resumable(true, false) || s.state != "INTENT" || !s.ContinuationMatches {
				return errors.Join(load.ErrUnknown, err)
			}
		}
		if err := m.advanceGenerator(ctx, o, s, "EXPECTED"); err != nil {
			return err
		}
	}
	return m.checkGeneratorSteps(ctx, p, sealed, tables, true, true)
}

func (m *migration) verifyGenerators(ctx context.Context, p plan.Plan, sealed capture.Manifest, tables []load.Generation, shapes []verify.TargetShape) ([]verify.Generator, error) {
	jobs, err := generatorJobs(p, sealed, tables)
	if err != nil {
		return nil, err
	}
	valid := map[string]bool{}
	for i, t := range tables {
		valid[t.TableID] = shapes[i].Matches && t.PhysicalID == shapes[i].PhysicalID
	}
	var out []verify.Generator
	for _, w := range jobs {
		s, err := m.generatorState(ctx, w, w.column == "" || valid[w.table.StableID])
		if err != nil {
			return nil, err
		}
		out = append(out, s.Generator)
	}
	return out, nil
}
