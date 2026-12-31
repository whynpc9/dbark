//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
)

func OpenRecovery(ctx context.Context, c config.Target, report profile.Report) (load.RecoveryTarget, error) {
	return openGuarded(ctx, c, report)
}

func OpenObserver(ctx context.Context, c config.Target, report profile.Report) (load.Observer, error) {
	return openMigration(ctx, c, report, false)
}

// Bind the actual control objects, including their physical identities and
// immediate, enabled primary keys. A replacement with copied rows, or a
// dropped unique claim constraint, must fail before a recovery transaction.
func (m *migration) ControlHash(ctx context.Context) (string, error) {
	rows, err := m.control.QueryContext(ctx, `SELECT O.OBJECT_NAME,O.OBJECT_ID,T.COLUMN_ID,T.COLUMN_NAME,
		T.DATA_TYPE,T.DATA_LENGTH,COALESCE(T.DATA_PRECISION,0),COALESCE(T.DATA_SCALE,0),
		T.NULLABLE,T.DATA_DEFAULT,COALESCE(K.POSITION,0)
		FROM USER_OBJECTS O JOIN USER_TAB_COLUMNS T ON T.TABLE_NAME=O.OBJECT_NAME
		LEFT JOIN (SELECT C.TABLE_NAME,CC.COLUMN_NAME,CC.POSITION FROM USER_CONSTRAINTS C
			JOIN USER_CONS_COLUMNS CC ON C.TABLE_NAME=CC.TABLE_NAME AND C.CONSTRAINT_NAME=CC.CONSTRAINT_NAME
			WHERE C.CONSTRAINT_TYPE='P' AND C.STATUS='ENABLED' AND C.VALIDATED='VALIDATED'
				AND C.DEFERRABLE='NOT DEFERRABLE' AND C.DEFERRED='IMMEDIATE') K
			ON T.TABLE_NAME=K.TABLE_NAME AND T.COLUMN_NAME=K.COLUMN_NAME
		WHERE O.OBJECT_TYPE='TABLE' AND O.STATUS='VALID' AND O.OBJECT_NAME IN
			('MIGRATION_JOBS','DDL_STEPS','TABLE_GENERATIONS','CHUNK_RECEIPTS','TABLE_RECEIPTS')
		ORDER BY O.OBJECT_NAME,T.COLUMN_ID`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	type column struct {
		Table, Name, Type, Nullable            string
		Default                                sql.NullString
		PhysicalID                             int64
		Ordinal, Length, Precision, Scale, Key int
	}
	var columns []column
	keys := make(map[string]int)
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.Table, &c.PhysicalID, &c.Ordinal, &c.Name, &c.Type, &c.Length,
			&c.Precision, &c.Scale, &c.Nullable, &c.Default, &c.Key); err != nil {
			return "", err
		}
		if c.Key > 0 {
			keys[c.Table]++
		}
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if keys["MIGRATION_JOBS"] != 1 || keys["DDL_STEPS"] != 2 || keys["TABLE_GENERATIONS"] != 3 ||
		keys["CHUNK_RECEIPTS"] != 4 || keys["TABLE_RECEIPTS"] != 3 {
		return "", artifact.ErrInvalid
	}
	return artifact.Hash(columns)
}

func (m *migration) checkBinding(ctx context.Context, b load.Binding) (string, error) {
	if m.id != b.DestinationID {
		return "", artifact.ErrInvalid
	}
	sum, err := m.ControlHash(ctx)
	if err != nil {
		return "", err
	}
	if sum != b.ControlHash {
		return "", artifact.ErrInvalid
	}
	return m.job(ctx, b.Identity)
}

// Progress uses a single statement for the job state and committed counts.
// It takes no controller locks and does not require a live source or key.
// Only resume/verify match individual descriptors to the sealed capture.
func (m *migration) Progress(ctx context.Context, b load.Binding) (load.Progress, error) {
	var p load.Progress
	if _, err := m.checkBinding(ctx, b); err != nil {
		return p, err
	}
	var total, jobs, gens, live int
	err := m.control.QueryRowContext(ctx, `SELECT J.JOB_STATE,
		(SELECT COUNT(*) FROM MIGRATION_JOBS),
		(SELECT COUNT(*) FROM TABLE_GENERATIONS),
		(SELECT COUNT(*) FROM TABLE_GENERATIONS G JOIN USER_OBJECTS O ON O.OBJECT_ID=G.PHYSICAL_ID
			WHERE G.RUN_ID=? AND G.GENERATION_NO=1 AND O.OBJECT_TYPE='TABLE' AND O.STATUS='VALID'),
		(SELECT COUNT(*) FROM CHUNK_RECEIPTS),R.QTY,R.LOADED
		FROM MIGRATION_JOBS J CROSS JOIN
			(SELECT COUNT(*) QTY,COALESCE(SUM(C.ROW_QTY),0) LOADED FROM CHUNK_RECEIPTS C
			JOIN TABLE_GENERATIONS G ON G.RUN_ID=C.RUN_ID AND G.TABLE_ID=C.TABLE_ID
				AND G.GENERATION_NO=C.GENERATION_NO AND G.PHYSICAL_ID=C.PHYSICAL_ID
			WHERE C.RUN_ID=? AND C.PLAN_HASH=? AND C.CAPTURE_HASH=? AND C.COMPLETED=1
				AND C.ROW_QTY>=0 AND C.DATA_DIGEST IS NOT NULL
				AND C.CLAIM_SID=C.FINAL_SID AND C.CLAIM_XID=C.FINAL_XID) R
		WHERE J.NAMESPACE_KEY=? AND J.OWNER_RUN_ID=?`, b.RunID, b.RunID, b.PlanHash, b.CaptureHash, b.NamespaceKey, b.RunID).
		Scan(&p.Status, &jobs, &gens, &live, &total, &p.CompletedChunks, &p.LoadedRows)
	if err != nil {
		return p, err
	}
	if jobs != 1 || gens != len(b.Tables) || live != gens || total != p.CompletedChunks {
		return p, target.ErrReceipt
	}
	return p, nil
}

func (m *migration) InspectLoad(ctx context.Context, b load.Binding, p plan.Plan, sealed capture.Manifest) (load.Ledger, error) {
	var l load.Ledger
	if err := m.Check(ctx); err != nil {
		return l, err
	}
	state, err := m.checkBinding(ctx, b)
	if err != nil {
		return l, err
	}
	if state != "LOADING" && state != "DATA_LOADED" {
		return l, artifact.ErrInvalid
	}
	m.owner = b.Identity
	scope, err := m.scope(ctx, p)
	if err != nil {
		return l, err
	}
	if !scope.exact {
		return l, artifact.ErrInvalid
	}
	l.Status, l.Published = state, make(map[string]bool)
	l.Completed, err = m.readChunks(ctx, b.Tables, sealed.Tables, false)
	if err != nil {
		return l, err
	}
	pending := false
	for i, o := range p.Tables() {
		g, t := b.Tables[i], sealed.Tables[i]
		steps, err := m.reconcileSteps(ctx, o, g, state == "DATA_LOADED")
		if err != nil {
			return l, err
		}
		for _, s := range steps {
			if s.Deferred && s.state != "PENDING" && scope.tables != len(b.Tables) {
				return l, artifact.ErrInvalid
			}
		}
		ddl, err := sealed.CreateTable(p, o)
		if err != nil {
			return l, err
		}
		published, err := m.tableState(ctx, o, g, t, ddl)
		if err != nil {
			return l, err
		}
		if published && pending || !published && state == "DATA_LOADED" {
			return l, target.ErrReceipt
		}
		for _, c := range t.Chunks {
			if published && !l.Completed[c.ID] || pending && l.Completed[c.ID] {
				return l, target.ErrReceipt
			}
		}
		if published {
			l.Published[t.ID] = true
		} else {
			pending = true
		}
	}
	if scope.tables != len(l.Published) {
		return l, target.ErrReceipt
	}
	if err := m.checkGeneratorSteps(ctx, p, sealed, b.Tables, scope.tables == len(b.Tables), state == "DATA_LOADED"); err != nil {
		return l, err
	}
	return l, m.Check(ctx)
}

func (m *migration) tableState(ctx context.Context, o plan.Entry, g load.Generation, t capture.Table, ddl string) (bool, error) {
	var state, runID, tableID, stepRun, stepState, shape, expected string
	var receiptRun, manifest sql.NullString
	var chunks, rows, physical sql.NullInt64
	err := m.control.QueryRowContext(ctx, `SELECT G.RUN_ID,G.TABLE_ID,G.LOAD_STATE,G.SHAPE_HASH,
		D.RUN_ID,D.STEP_STATE,D.EXPECTED_HASH,R.RUN_ID,R.PHYSICAL_ID,R.MANIFEST_HASH,R.CHUNK_QTY,R.ROW_QTY
		FROM TABLE_GENERATIONS G JOIN DDL_STEPS D ON D.RUN_ID=G.RUN_ID
			AND D.STEP_ID=G.TABLE_ID AND D.PHYSICAL_ID=G.PHYSICAL_ID
		LEFT JOIN TABLE_RECEIPTS R ON R.RUN_ID=G.RUN_ID AND R.TABLE_ID=G.TABLE_ID AND R.GENERATION_NO=G.GENERATION_NO
		WHERE G.RUN_ID=? AND G.TABLE_ID=? AND G.GENERATION_NO=? AND G.PHYSICAL_ID=?`,
		m.owner.RunID, g.TableID, g.Number, g.PhysicalID).Scan(&runID, &tableID, &state, &shape, &stepRun, &stepState, &expected,
		&receiptRun, &physical, &manifest, &chunks, &rows)
	if errors.Is(err, sql.ErrNoRows) {
		return false, artifact.ErrInvalid
	}
	if err != nil {
		return false, err
	}
	if runID != m.owner.RunID || stepRun != runID || tableID != g.TableID || shape != o.Fingerprint ||
		stepState != "EXPECTED" || expected != artifact.SHA256([]byte(ddl)) {
		return false, artifact.ErrInvalid
	}
	if state == "LOADING" && !physical.Valid {
		return false, nil
	}
	hash, err := artifact.Hash(t)
	if err != nil || state != "DATA_LOADED" || receiptRun.String != runID || physical.Int64 != g.PhysicalID ||
		manifest.String != hash || chunks.Int64 != int64(len(t.Chunks)) || !rows.Valid || rows.Int64 != t.Rows {
		return false, target.ErrReceipt
	}
	return true, nil
}
