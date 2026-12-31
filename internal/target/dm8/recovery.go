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

func OpenRecovery(ctx context.Context, c config.Target, report profile.Report) (load.Destination, error) {
	return openGuarded(ctx, c, report)
}

func OpenObserver(ctx context.Context, c config.Target, report profile.Report) (load.Observer, error) {
	return openMigration(ctx, c, report, false)
}

func (m *migration) checkBinding(ctx context.Context, b load.Binding) (string, error) {
	if m.id != b.DestinationID || b.Preparing {
		return "", artifact.ErrInvalid
	}
	sum, err := m.controlHash(ctx, nil)
	if err != nil {
		return "", err
	}
	if sum != b.ControlHash {
		return "", artifact.ErrInvalid
	}
	m.legacySteps = b.FormatVersion == 1
	return m.job(ctx, b.Identity)
}

// Progress uses a single statement for the job state and committed counts.
// It takes no controller locks and does not require a live source or key.
// Only resume/verify match individual descriptors to the sealed capture.
func (m *migration) Progress(ctx context.Context, dir string, b load.Binding) (load.Progress, error) {
	var p load.Progress
	if b.Preparing {
		// The ledger may not yet exist. The anchored ownership table
		// can attest only to PREPARING, never to loaded data.
		j, err := readBootstrap(dir, b.Identity)
		if err != nil || j.Confirmed == 0 || m.id != b.DestinationID {
			return p, artifact.ErrInvalid
		}
		for i, step := range j.Steps[:j.Confirmed] {
			if _, err := m.controlColumns(ctx, step.Name, controls[i], step.PhysicalID); err != nil {
				return p, err
			}
		}
		state, err := m.job(ctx, b.Identity)
		if err != nil || state != "PREPARING" {
			return p, errors.Join(artifact.ErrInvalid, err)
		}
		return load.Progress{Status: state}, nil
	}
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
	wantGens := len(b.Tables)
	if p.Status == "PREPARING" && !m.legacySteps {
		wantGens = 0
	}
	if jobs != 1 || gens != wantGens || live != gens || total != p.CompletedChunks {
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
	m.owner = b.Identity
	if state == "PREPARING" {
		if m.legacySteps {
			return l, artifact.ErrInvalid
		}
		if err := m.activate(ctx, b, p, sealed); err != nil {
			return l, err
		}
		state = "LOADING"
	}
	if state != "LOADING" && state != "DATA_LOADED" {
		return l, artifact.ErrInvalid
	}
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
