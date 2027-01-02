//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"github.com/whynpc9/dbark/internal/value"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/verify"
)

// OpenVerifier acquires the same controller locks as apply, without access
// to create, repair or replace business tables through the returned interface.
func OpenVerifier(ctx context.Context, c config.Target, report profile.Report) (verify.Target, error) {
	return openGuarded(ctx, c, report)
}

const ownerWhere = `NAMESPACE_KEY=? AND OWNER_RUN_ID=? AND PLAN_HASH=? AND CAPTURE_HASH=?
	AND TARGET_IDENTITY=? AND SOURCE_IDENTITY=? AND EPOCH_HASH=? AND PROFILE_ID=?
	AND MAPPING_VERSION=? AND ENCODING_VERSION=? AND WRITE_STRATEGY=?`

func ownerArgs(id load.Identity) []any {
	return []any{id.NamespaceKey, id.RunID, id.PlanHash, id.CaptureHash, id.TargetIdentity, id.SourceIdentity,
		id.EpochHash, id.ProfileID, id.Rules, id.Encoding, id.Strategy}
}

func (m *migration) job(ctx context.Context, expected load.Identity) (string, error) {
	var status string
	// Compare in Go as well. SQL string equality can ignore padding.
	id := load.Identity{DestinationID: m.id}
	err := m.control.QueryRowContext(ctx, `SELECT OWNER_RUN_ID, PLAN_HASH, CAPTURE_HASH,
		TARGET_IDENTITY, SOURCE_IDENTITY, EPOCH_HASH, PROFILE_ID, MAPPING_VERSION,
		ENCODING_VERSION, WRITE_STRATEGY, NAMESPACE_KEY, JOB_STATE
		FROM MIGRATION_JOBS WHERE NAMESPACE_KEY=?`, m.id.NamespaceKey).Scan(&id.RunID, &id.PlanHash,
		&id.CaptureHash, &id.TargetIdentity, &id.SourceIdentity, &id.EpochHash, &id.ProfileID, &id.Rules,
		&id.Encoding, &id.Strategy, &id.NamespaceKey, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", artifact.ErrInvalid
	}
	if err != nil {
		return "", err
	}
	if id != expected {
		return "", artifact.ErrInvalid
	}
	return status, nil
}

func (m *migration) BeginVerification(ctx context.Context, r load.Binding) error {
	if r.DestinationID != m.id || m.owner.RunID != "" {
		return artifact.ErrInvalid
	}
	if err := m.Quiescent(ctx); err != nil {
		return err
	}
	status, err := m.checkBinding(ctx, r)
	if err != nil {
		return err
	}
	switch status {
	case "DATA_LOADED", "VERIFYING", "BLOCKED", "SAMPLED", "READY_FOR_CUTOVER":
	default:
		return artifact.ErrInvalid
	}
	if err := privateAccess(ctx, m.control); err != nil {
		return err
	}
	m.owner = r.Identity
	if m.programs != nil {
		if err := m.requireProgramSteps(ctx); err != nil {
			return err
		}
	}
	if status == "VERIFYING" {
		return nil
	}
	return m.setVerificationState(ctx, status, "VERIFYING")
}

func (m *migration) FinishVerification(ctx context.Context, status string) error {
	if status != "READY_FOR_CUTOVER" && status != "BLOCKED" && status != "SAMPLED" {
		return artifact.ErrInvalid
	}
	if m.programs != nil || len(m.prerequisites) > 0 {
		if err := m.programGuard(ctx); err != nil {
			return err
		}
		if _, err := m.programInventory(ctx); err != nil {
			return err
		}
	} else if err := privateAccess(ctx, m.control); err != nil {
		return err
	}
	return m.setVerificationState(ctx, "VERIFYING", status)
}

func (m *migration) setVerificationState(ctx context.Context, old, next string) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	args := append([]any{next}, ownerArgs(m.owner)...)
	err := exactlyOne(m.control.ExecContext(ctx, "UPDATE MIGRATION_JOBS SET JOB_STATE=? WHERE "+ownerWhere+" AND JOB_STATE=?", append(args, old)...))
	if err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

type scope struct {
	prerequisites           map[string]int64
	exact                   bool
	tables, chunks, indexes int
}

func (m *migration) scope(ctx context.Context, p plan.Plan, whole wholeInventory, viewShapes []verify.ViewShape) (s scope, err error) {
	// Indexes and constraints are checked separately from the object name set.
	expected := map[string]bool{"MIGRATION_JOBS": true, "TABLE_GENERATIONS": true, "CHUNK_RECEIPTS": true,
		"TABLE_RECEIPTS": true, "DDL_STEPS": true}
	entries := p.Tables()
	views := map[string]bool{}
	for i, o := range p.Views() {
		if viewShapes[i].PhysicalID > 0 {
			views[o.PhysicalName()] = true
		}
	}
	programs, err := m.inspectPrograms(ctx, p)
	if err != nil {
		return s, err
	}
	if len(m.prerequisites) > 0 {
		s.prerequisites = map[string]int64{}
		for _, fn := range m.prerequisites {
			s.prerequisites[fn.id] = programs[fn.name]
		}
	}
	stepCount := len(m.prerequisites) + len(viewShapes) + len(entries) + len(whole.retained) + len(whole.current)
	if m.programs != nil {
		stepCount += len(m.programs.Plan.Units)
	}
	for _, name := range whole.retained {
		expected[name] = true
	}
	sequences := map[string]bool{}
	for _, o := range p.Generators() {
		stepCount++
		if o.Kind == "sequence" {
			sequences[o.PhysicalName()] = true
		}
	}
	for _, o := range entries {
		name := o.PhysicalName()
		if stage, ok := whole.staged[o.StableID]; ok {
			name = stage.PhysicalName()
		}
		expected[name] = true
		steps, err := o.StructureSteps()
		if err != nil {
			return s, err
		}
		stepCount += len(steps)
	}
	rows, err := m.control.QueryContext(ctx, `SELECT OBJECT_NAME,OBJECT_TYPE,STATUS,OBJECT_ID FROM USER_OBJECTS`)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	s.exact = true
	for rows.Next() {
		var name, kind, status string
		var id int64
		if err := rows.Scan(&name, &kind, &status, &id); err != nil {
			return s, err
		}
		if status != "VALID" {
			s.exact = false
		}
		switch kind {
		case "INDEX", "CONSTRAINT":
		case "FUNCTION", "PROCEDURE", "TRIGGER":
			if id <= 0 || programs[name] != id {
				s.exact = false
			}
			delete(programs, name)
		case "VIEW":
			if !views[name] {
				s.exact = false
			}
			delete(views, name)
		case "SEQUENCE":
			if !sequences[name] {
				s.exact = false
			}
			delete(sequences, name)
		case "TABLE":
			if !expected[name] {
				s.exact = false
			}
			delete(expected, name)
		default:
			s.exact = false
		}
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	if err := rows.Close(); err != nil {
		return s, err
	}
	if len(expected) != 0 || len(sequences) != 0 || len(views) > 0 || len(programs) > 0 {
		s.exact = false
	}
	var jobs, gens, ddl, invalid int
	err = m.control.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM MIGRATION_JOBS),
		(SELECT COUNT(*) FROM TABLE_GENERATIONS),
		(SELECT COUNT(*) FROM DDL_STEPS),
		(SELECT COUNT(*) FROM TABLE_RECEIPTS),
		(SELECT COUNT(*) FROM CHUNK_RECEIPTS),
		(SELECT COUNT(*) FROM USER_INDEXES WHERE GENERATED<>'Y'),
		(SELECT COUNT(*) FROM USER_INDEXES WHERE STATUS<>'VALID')
		FROM DUAL`).Scan(&jobs, &gens, &ddl, &s.tables, &s.chunks, &s.indexes, &invalid)
	if err != nil {
		return s, err
	}
	n := len(entries)
	if jobs != 1 || gens != n+len(whole.retained) || ddl != stepCount || invalid != 0 {
		s.exact = false
	}
	return s, nil
}

func (m *migration) Inventory(ctx context.Context, r load.Run, p plan.Plan, sealed capture.Manifest) (verify.Inventory, error) {
	var result verify.Inventory
	if err := m.Check(ctx); err != nil {
		return result, err
	}
	if m.programs != nil || p.Prerequisites != nil {
		if err := m.programGuard(ctx); err != nil {
			return result, err
		}
		if err := m.checkWriters(ctx, m.control, p, r.Tables); err != nil {
			return result, err
		}
	}
	if r.Identity != m.owner {
		return result, artifact.ErrInvalid
	}
	whole, wholeErr := m.inspectWhole(ctx, p, sealed)
	if wholeErr != nil && !errors.Is(wholeErr, artifact.ErrInvalid) && !errors.Is(wholeErr, target.ErrReceipt) {
		return result, wholeErr
	}
	views, err := m.viewInventory(ctx, p, true, true)
	if err != nil {
		return result, err
	}
	result.Views = views
	scope, err := m.scope(ctx, p, whole, views)
	if err != nil {
		return result, err
	}
	result.Prerequisites = scope.prerequisites
	entries := p.Tables()
	active := whole.batches
	for _, t := range sealed.Tables {
		active += len(t.Chunks)
	}
	result.ExactScope = wholeErr == nil && len(whole.staged) == 0 && scope.exact && scope.tables == len(entries) &&
		r.CompletedChunks == active && scope.chunks == active+whole.oldBatches
	// Recovery allows a pending view to be absent. Verification requires
	// every published view to have a live physical identity.
	for _, view := range views {
		if view.PhysicalID <= 0 {
			result.ExactScope = false
		}
	}

	for i, o := range entries {
		shape, err := m.inspectTable(ctx, o)
		if err != nil {
			return result, err
		}
		g, t := r.Tables[i], sealed.Tables[i]
		if o.Direct != nil {
			shape.Receipts = whole.current[t.ID].state == "DATA_LOADED"
		} else {
			statement, err := sealed.CreateTable(p, o)
			if err != nil {
				return result, err
			}
			manifest, err := artifact.Hash(t)
			if err != nil {
				return result, err
			}
			var found int
			err = m.control.QueryRowContext(ctx, `SELECT COUNT(*) FROM TABLE_GENERATIONS G
			JOIN TABLE_RECEIPTS R ON R.RUN_ID=G.RUN_ID AND R.TABLE_ID=G.TABLE_ID
				AND R.GENERATION_NO=G.GENERATION_NO AND R.PHYSICAL_ID=G.PHYSICAL_ID
			JOIN DDL_STEPS D ON D.RUN_ID=G.RUN_ID AND D.STEP_ID=G.TABLE_ID AND D.PHYSICAL_ID=G.PHYSICAL_ID
			WHERE G.RUN_ID=? AND G.TABLE_ID=? AND G.GENERATION_NO=? AND G.PHYSICAL_ID=? AND G.SHAPE_HASH=?
				AND G.LOAD_STATE='DATA_LOADED' AND D.STEP_STATE='EXPECTED' AND D.EXPECTED_HASH=?
				AND R.MANIFEST_HASH=? AND R.CHUNK_QTY=? AND R.ROW_QTY=?`,
				r.RunID, g.TableID, g.Number, g.PhysicalID, o.Fingerprint, artifact.SHA256([]byte(statement)), manifest, len(t.Chunks), t.Rows).Scan(&found)
			if err != nil {
				return result, err
			}
			err = m.checkChunks(ctx, g, t)
			if err != nil && !errors.Is(err, target.ErrReceipt) {
				return result, err
			}
			shape.Receipts = found == 1 && err == nil
		}
		steps, err := m.readSteps(ctx, o, g, true)
		if err != nil {
			if !errors.Is(err, artifact.ErrInvalid) {
				return result, err
			}
			shape.Receipts = false
		}
		scope.indexes -= installedIndexes(steps)
		if shape.Matches && shape.Constraints && shape.PhysicalID == g.PhysicalID {
			if err := m.validateRows(ctx, o, &shape); err != nil {
				return result, err
			}
		}
		result.Tables = append(result.Tables, shape)
	}
	result.ExactScope = result.ExactScope && scope.indexes == 0
	result.Generators, err = m.verifyGenerators(ctx, p, sealed, r.Tables, result.Tables)
	if err != nil {
		return result, err
	}
	return result, nil
}

func (m *migration) Count(ctx context.Context, o plan.Entry) (int64, error) {
	if err := m.Check(ctx); err != nil {
		return 0, err
	}
	var n int64
	err := m.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+o.TargetName).Scan(&n)
	return n, err
}

// Scan deliberately has neither range predicates nor ORDER BY. Fetch
// exact decimals as native decimal text and keep all character bytes.
func (m *migration) Scan(ctx context.Context, o plan.Entry, visit func([]any) error) error {
	return m.scanVerification(ctx, o, "", visit)
}

// Only the proven integer-key diagnostic merge asks for ordering. Include
// both tails and all gaps, even when the source table was empty.
func (m *migration) ScanByKey(ctx context.Context, o plan.Entry, visit func([]any) error) error {
	if _, ok := o.OrderedIntegerKey(); !ok {
		return artifact.ErrInvalid
	}
	return m.scanVerification(ctx, o, " ORDER BY "+quoteColumn(o.Physical().PrimaryKey[0])+" ASC", visit)
}

func (m *migration) scanVerification(ctx context.Context, o plan.Entry, suffix string, visit func([]any) error) error {
	c, _, err := m.pin(ctx, m.db)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := scanStored(ctx, c, o, suffix, nil, visit); err != nil {
		return err
	}
	return m.Check(ctx)
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Read the actual stored values. No source transformation is applied on
// either the transactional readback or the independent full scan.
func scanStored(ctx context.Context, c queryer, o plan.Entry, suffix string, args []any, visit func([]any) error) error {
	fields := make([]string, len(o.Columns))
	columns := o.Physical().Columns
	for i, col := range columns {
		q := quoteColumn(col.Name)
		switch col.Type {
		case "decimal", "numeric", "money", "smallmoney":
			q = "CAST(" + q + " AS VARCHAR(64))"
		case "tinyint", "smallint", "int", "bit":
			q = "CAST(" + q + " AS BIGINT)"
		case "date":
			q = "TO_CHAR(" + q + ",'YYYY-MM-DD')"
		case "time":
			q = "TO_CHAR(" + q + ",'HH24:MI:SS.FF6')"
		case "datetime", "smalldatetime", "datetime2":
			q = "TO_CHAR(" + q + ",'YYYY-MM-DD HH24:MI:SS.FF7')"
		case "datetimeoffset":
			q = "TO_CHAR(" + q + ",'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM')"
		}
		fields[i] = q
	}
	rows, err := c.QueryContext(ctx, "SELECT "+strings.Join(fields, ",")+" FROM "+o.TargetName+suffix, args...)
	if err != nil {
		return err
	}
	stream := source.NewStream(rows, len(fields))
	defer stream.Close()
	for stream.Next(ctx) {
		row, err := stream.Row().Own()
		if err != nil {
			return err
		}
		for i, col := range o.Columns {
			row[i], err = readValue(columns[i].Type, row[i])
			if t, ok := row[i].(time.Time); ok && err == nil && col.Postgres != nil {
				row[i], err = value.CivilText(col.Type, t)
			}
			if err != nil {
				return err
			}
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	return stream.Err()
}
