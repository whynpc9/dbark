//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/structure"
)

type initialStep struct {
	creation
	function   *deploy.Unit
	sourceHash string
	entry      plan.Entry
	physical   int64
	published  bool
}

func (m *migration) initialSteps(ctx context.Context, p plan.Plan, sealed capture.Manifest) ([]initialStep, error) {
	steps, err := m.prerequisiteSteps(ctx, p)
	if err != nil {
		return nil, err
	}
	add := func(o plan.Entry, kind, name, id, ddl string) error {
		d, err := m.creation(kind, name, id, ddl)
		if err != nil {
			return err
		}
		steps = append(steps, initialStep{creation: d, entry: o})
		return nil
	}
	for _, o := range p.Generators() {
		if o.Kind == "sequence" {
			if err := add(o, "SEQUENCE", o.PhysicalName(), o.StableID, o.SequenceDDL()); err != nil {
				return nil, err
			}
		}
	}
	for _, o := range p.Tables() {
		physical := o
		if o.Direct != nil {
			physical = m.stage(o, 1)
		}
		ddl, err := sealed.CreateTable(p, physical)
		if err != nil {
			return nil, err
		}
		if err := add(o, "TABLE", physical.PhysicalName(), o.StableID, ddl); err != nil {
			return nil, err
		}
		members, err := o.StructureSteps()
		if err != nil {
			return nil, err
		}
		for _, s := range members {
			if !s.Deferred {
				if err := add(o, "INDEX", s.Name, s.ID, s.SQL); err != nil {
					return nil, err
				}
			}
		}
	}
	return steps, nil
}

// Recover only a prefix of this exact schedule. A private name is admissible
// only after the corresponding target intent exists. Check the whole schema
// before advancing any interrupted step.
func (m *migration) readInitial(ctx context.Context, steps []initialStep, sealed bool) (map[string]string, error) {
	var data int
	if err := m.control.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM TABLE_GENERATIONS)
		+(SELECT COUNT(*) FROM CHUNK_RECEIPTS)+(SELECT COUNT(*) FROM TABLE_RECEIPTS) FROM DUAL`).Scan(&data); err != nil {
		return nil, err
	}
	if data != 0 {
		return nil, artifact.ErrInvalid
	}
	byID := map[string]*initialStep{}
	for i := range steps {
		byID[steps[i].id] = &steps[i]
	}
	if len(byID) != len(steps) {
		return nil, artifact.ErrInvalid
	}
	rows, err := m.control.QueryContext(ctx, `SELECT RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE,PHYSICAL_ID FROM DDL_STEPS`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var run, id, hash, state string
		var physical sql.NullInt64
		if err := rows.Scan(&run, &id, &hash, &state, &physical); err != nil {
			return nil, err
		}
		s := byID[id]
		if s == nil || run != m.owner.RunID || hash != s.hash || physical.Valid && physical.Int64 <= 0 ||
			state != "INTENT" && state != "EXPECTED" || state == "EXPECTED" && !physical.Valid {
			return nil, artifact.ErrInvalid
		}
		if s.function != nil && (state != "EXPECTED" || s.physical != 0 && s.physical != physical.Int64) {
			return nil, artifact.ErrInvalid
		}
		delete(byID, id)
		s.physical, s.published = physical.Int64, state == "EXPECTED"
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	fresh := len(steps) > 0 && len(byID) == len(steps)
	if !fresh && len(byID) > 0 || fresh && sealed {
		return nil, artifact.ErrInvalid
	}
	for _, s := range steps {
		if s.function != nil {
			if !s.published || s.physical <= 0 {
				return nil, artifact.ErrInvalid
			}
			if _, err := m.observePrerequisite(ctx, s, "EXPECTED", s.physical); err != nil {
				return nil, err
			}
		}
	}
	installed, err := m.initialScope(ctx, steps, fresh, sealed)
	if err != nil {
		return nil, err
	}
	if fresh {
		if err := m.recordIntents(ctx, steps); err != nil {
			return nil, errors.Join(load.ErrUnknown, err)
		}
	}
	return installed, nil
}

type objectKey struct{ kind, name string }

func (m *migration) namespaceObjects(ctx context.Context) (map[objectKey]int64, error) {
	rows, err := m.control.QueryContext(ctx, `SELECT O.OBJECT_TYPE,O.OBJECT_NAME,O.OBJECT_ID,O.STATUS
		FROM USER_OBJECTS O WHERE O.OBJECT_TYPE<>'CONSTRAINT' AND NOT EXISTS
		(SELECT 1 FROM USER_INDEXES I WHERE O.OBJECT_TYPE='INDEX' AND I.INDEX_NAME=O.OBJECT_NAME AND I.GENERATED='Y')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	objects := map[objectKey]int64{}
	for rows.Next() {
		var k objectKey
		var physical int64
		var status string
		if err := rows.Scan(&k.kind, &k.name, &physical, &status); err != nil {
			return nil, err
		}
		if status != "VALID" || physical <= 0 || objects[k] != 0 {
			return nil, artifact.ErrInvalid
		}
		objects[k] = physical
	}
	return objects, rows.Err()
}

func (m *migration) initialScope(ctx context.Context, steps []initialStep, fresh, sealed bool) (map[string]string, error) {
	objects, err := m.namespaceObjects(ctx)
	if err != nil {
		return nil, err
	}
	for _, ddl := range controls {
		k := objectKey{"TABLE", controlName(ddl)}
		if objects[k] == 0 {
			return nil, artifact.ErrInvalid
		}
		delete(objects, k)
	}
	return matchPrefix(objects, steps, fresh, sealed)
}

func matchPrefix(objects map[objectKey]int64, steps []initialStep, fresh, sealed bool) (map[string]string, error) {
	pending := false
	installed := map[string]string{}
	for _, s := range steps {
		var found []located
		for _, name := range []string{s.name, s.private} {
			k := objectKey{s.kind, name}
			if id := objects[k]; id != 0 {
				found = append(found, located{name, id})
				delete(objects, k)
			}
		}
		if fresh && s.function == nil && len(found) > 0 || sealed && !s.published ||
			pending && (len(found) > 0 || s.published || s.physical != 0) ||
			s.classify(found, s.physical, s.published) == conflicting {
			return nil, artifact.ErrInvalid
		}
		if len(found) == 1 {
			installed[s.id] = found[0].name
		}
		pending = !s.published
	}
	if len(objects) != 0 {
		return nil, artifact.ErrInvalid
	}
	return installed, nil
}

func (m *migration) recordIntents(ctx context.Context, steps []initialStep) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	tx, err := m.control.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, s := range steps {
		if s.function != nil {
			if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO DDL_STEPS (RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE,PHYSICAL_ID)
				VALUES(?,?,?,'EXPECTED',?)`, m.owner.RunID, s.id, s.hash, s.physical)); err != nil {
				return err
			}
			continue
		}
		if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO DDL_STEPS
			(RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE) VALUES (?,?,?,'INTENT')`, m.owner.RunID, s.id, s.hash)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (m *migration) Prepare(ctx context.Context, dir string, id load.Identity, p plan.Plan, sealed capture.Manifest, freeze func() error) ([]load.Generation, string, error) {
	if id.DestinationID != m.id || m.owner.RunID != "" || id.PlanHash != p.PlanHash {
		return nil, "", artifact.ErrInvalid
	}
	m.owner = id
	if err := privateAccess(ctx, m.control); err != nil {
		return nil, "", err
	}
	steps, err := m.initialSteps(ctx, p, sealed)
	if err != nil {
		return nil, "", err
	}
	if err := freeze(); err != nil {
		return nil, "", err
	}
	var functions []initialStep
	if p.Prerequisites != nil {
		functions = steps[:len(p.Prerequisites.Units)]
	}
	proofs, err := m.bootstrap(ctx, dir, functions, freeze)
	if err != nil {
		return nil, "", err
	}
	installed, err := m.readInitial(ctx, steps, false)
	if err != nil {
		return nil, "", err
	}
	gens := make([]load.Generation, 0, len(sealed.Tables))
	for _, s := range steps {
		if s.function != nil {
			continue
		}
		if err := freeze(); err != nil {
			return nil, "", err
		}
		if err := m.Check(ctx); err != nil {
			return nil, "", err
		}
		anchor := func(id int64) error {
			return exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET PHYSICAL_ID=? WHERE RUN_ID=? AND STEP_ID=?
				AND EXPECTED_HASH=? AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL`, id, m.owner.RunID, s.id, s.hash))
		}
		confirm := func(name string, id int64) error {
			installed[s.id] = name
			return m.confirmInitial(ctx, s, installed, sealed, id, gens)
		}
		physical, err := m.publish(ctx, s.creation, s.physical, s.published, confirm, anchor, freeze)
		if err != nil {
			return nil, "", err
		}
		if !s.published {
			if err := exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='EXPECTED' WHERE RUN_ID=? AND STEP_ID=?
				AND EXPECTED_HASH=? AND STEP_STATE='INTENT' AND PHYSICAL_ID=?`, m.owner.RunID, s.id, s.hash, physical)); err != nil {
				return nil, "", errors.Join(load.ErrUnknown, err)
			}
		}
		if s.kind == "TABLE" {
			gens = append(gens, load.Generation{TableID: s.id, Number: 1, PhysicalID: physical})
		}
	}
	hash, err := m.controlHash(ctx, proofs)
	return gens, hash, err
}

// At an interrupted index CREATE the table can have any completed index
// prefix plus the one currently being published. Validate exactly that set.
func initialEntry(o plan.Entry, installed map[string]string) plan.Entry {
	o.Object = o.Physical()
	o.Names = nil
	o.Name = installed[o.StableID]
	o.TargetName = quoteColumn(o.Name)
	if o.Layout != nil {
		layout := *o.Layout
		layout.Items = slices.DeleteFunc(slices.Clone(layout.Items), func(it plan.Item) bool {
			return deferredMember(o, it.Rule.Kind) || it.Rule.Kind == structure.Index && installed[it.ID] == ""
		})
		for i, it := range layout.Items {
			if it.Rule.Kind == structure.Index {
				layout.Items[i].Name = installed[it.ID]
			}
		}
		o.Layout = &layout
	}
	return o
}

func (m *migration) confirmInitial(ctx context.Context, s initialStep, installed map[string]string, sealed capture.Manifest, physical int64, gens []load.Generation) error {
	o := initialEntry(s.entry, installed)
	if s.kind == "SEQUENCE" {
		var live generatorState
		if err := m.sequence(ctx, o, o.Counter.Start, &live); err != nil {
			return err
		}
		if !live.StructureMatches || !live.atStart || live.PhysicalID != physical {
			return artifact.ErrInvalid
		}
		return nil
	}
	if s.kind == "INDEX" {
		if len(gens) == 0 || gens[len(gens)-1].TableID != o.StableID {
			return artifact.ErrInvalid
		}
		physical = gens[len(gens)-1].PhysicalID
	}
	shape, err := m.inspectTable(ctx, o)
	if err != nil {
		return err
	}
	if !shape.Matches || !shape.Constraints || shape.PhysicalID != physical {
		return artifact.ErrInvalid
	}
	var rows int64
	if err := m.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+o.TargetName).Scan(&rows); err != nil {
		return err
	}
	if rows != 0 {
		return artifact.ErrInvalid
	}
	if o.Counter != nil {
		for _, c := range o.Columns {
			if c.Ordinal != o.Counter.Column {
				continue
			}
			for _, g := range sealed.Generators {
				if g.ID != o.StableID {
					continue
				}
				var live generatorState
				if err := m.identity(ctx, o, c.Name, g.Next, &live); err != nil {
					return err
				}
				if live.PhysicalID == physical && live.StructureMatches && live.ContinuationMatches {
					return nil
				}
			}
		}
		return artifact.ErrInvalid
	}
	return nil
}

// The binding is durable before activation. The job state, all generation
// rows and all deferred intents commit together, independently of the DDL.
func (m *migration) activate(ctx context.Context, b load.Binding, p plan.Plan, sealed capture.Manifest) error {
	if err := m.Quiescent(ctx); err != nil {
		return err
	}
	steps, err := m.initialSteps(ctx, p, sealed)
	if err != nil {
		return err
	}
	installed, err := m.readInitial(ctx, steps, true)
	if err != nil {
		return err
	}
	n := 0
	for _, s := range steps {
		// The complete table shape includes every secondary index.
		if s.kind == "INDEX" || s.function != nil {
			continue
		}
		if err := m.confirmInitial(ctx, s, installed, sealed, s.physical, nil); err != nil {
			return err
		}
		if s.kind == "TABLE" {
			if n >= len(b.Tables) || b.Tables[n].PhysicalID != s.physical || b.Tables[n].TableID != s.id {
				return artifact.ErrInvalid
			}
			n++
		}
	}
	if n != len(b.Tables) {
		return artifact.ErrInvalid
	}
	if err := m.Check(ctx); err != nil {
		return err
	}
	if err := m.precompileViews(ctx, p); err != nil {
		return err
	}
	activationCheckpoint()
	if err := m.startLoading(ctx, steps, p.Views()); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

func (m *migration) startLoading(ctx context.Context, steps []initialStep, views []plan.Entry) error {
	tx, err := m.control.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	run := m.owner.RunID
	for _, s := range steps {
		o := s.entry
		switch s.kind {
		case "SEQUENCE":
			if err := exactlyOne(tx.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='PENDING',EXPECTED_HASH=?
				WHERE RUN_ID=? AND STEP_ID=? AND STEP_STATE='EXPECTED' AND EXPECTED_HASH=? AND PHYSICAL_ID=?`,
				m.generatorHash(o, s.physical), run, s.id, s.hash, s.physical)); err != nil {
				return err
			}
		case "TABLE":
			state := "LOADING"
			if o.Direct != nil {
				state = "READY"
			}
			if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO TABLE_GENERATIONS
				(RUN_ID,TABLE_ID,GENERATION_NO,PHYSICAL_ID,SHAPE_HASH,LOAD_STATE) VALUES (?,?,1,?,?,?)`,
				run, s.id, s.physical, o.Fingerprint, state)); err != nil {
				return err
			}
			pending := func(id, hash string) error {
				return exactlyOne(tx.ExecContext(ctx, `INSERT INTO DDL_STEPS (RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE,PHYSICAL_ID)
					VALUES (?,?,?,'PENDING',?)`, run, id, hash, s.physical))
			}
			if o.Direct != nil {
				pub := m.publication(o, load.Generation{TableID: s.id, Number: 1, PhysicalID: s.physical})
				if err := pending(pub.id, pub.hash); err != nil {
					return err
				}
			}
			if o.Counter != nil {
				if err := pending(o.GeneratorStep(), m.generatorHash(o, s.physical)); err != nil {
					return err
				}
			}
			members, err := o.StructureSteps()
			if err != nil {
				return err
			}
			for _, item := range members {
				if item.Deferred {
					if err := pending(item.ID, artifact.SHA256([]byte(item.SQL))); err != nil {
						return err
					}
				}
			}
		}
	}
	for _, o := range views {
		if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO DDL_STEPS (RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE)
 VALUES (?,?,?,'PENDING')`, run, o.StableID, o.Conversion.SelectHash)); err != nil {
			return err
		}
	}
	if err := exactlyOne(tx.ExecContext(ctx, "UPDATE MIGRATION_JOBS SET JOB_STATE='LOADING' WHERE JOB_STATE='PREPARING' AND "+ownerWhere, ownerArgs(m.owner)...)); err != nil {
		return err
	}
	return tx.Commit()
}
