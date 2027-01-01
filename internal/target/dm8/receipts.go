//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

// Match the complete sealed set to committed receipts before publishing
// table completion, including the one zero-row receipt for an empty table.
func (m *migration) CompleteTable(ctx context.Context, g load.Generation, t capture.Table) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	if err := m.checkChunks(ctx, g, t); err != nil {
		return err
	}
	generationCheckpoint("dm_before_table_receipt")
	return m.publishTable(ctx, g, t)
}

func (m *migration) checkChunks(ctx context.Context, g load.Generation, t capture.Table) error {
	done, err := m.readChunks(ctx, []load.Generation{g}, []capture.Table{t}, true)
	if err != nil {
		return err
	}
	if len(done) != len(t.Chunks) {
		return target.ErrReceipt
	}
	return nil
}

// Recovery scans the entire ledger in one statement, including any rows
// belonging to a different run or generation. Publication and verification
// use the same checks scoped to their individual table.
func (m *migration) readChunks(ctx context.Context, gens []load.Generation, tables []capture.Table, single bool) (map[string]bool, error) {
	type expected struct {
		g load.Generation
		c *capture.Chunk
	}
	id := m.owner
	index := make(map[string]expected)
	whole := make(map[string]bool)
	for i, t := range tables {
		if t.Whole != nil {
			whole[t.ID] = true
			continue
		}
		for j := range t.Chunks {
			c := &t.Chunks[j]
			index[c.ID] = expected{gens[i], c}
		}
	}
	query := `SELECT RUN_ID,TABLE_ID,GENERATION_NO,PHYSICAL_ID,PLAN_HASH,CAPTURE_HASH,
		CHUNK_ID,DESCRIPTOR_HASH,COALESCE(ROW_QTY,-1),COALESCE(DATA_DIGEST,'-'),
        CASE WHEN COMPLETED=1 AND CLAIM_SID=FINAL_SID AND CLAIM_XID=FINAL_XID THEN 1 ELSE 0 END
        FROM CHUNK_RECEIPTS`
	var args []any
	if single {
		query += " WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=?"
		args = []any{id.RunID, gens[0].TableID, gens[0].Number}
	}
	rows, err := m.control.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	done := make(map[string]bool)
	for rows.Next() {
		var g load.Generation
		var run, approval, sealed, key, descriptor, digest string
		var count int64
		var valid int
		if err := rows.Scan(&run, &g.TableID, &g.Number, &g.PhysicalID, &approval, &sealed, &key, &descriptor, &count, &digest, &valid); err != nil {
			return nil, err
		}
		if whole[g.TableID] {
			// Whole generations are validated as ordered receipt chains.
			// The scope check also accounts for every retained batch.
			continue
		}
		e, ok := index[key]
		if !ok || done[key] || valid != 1 || run != id.RunID || approval != id.PlanHash || sealed != id.CaptureHash ||
			e.g != g || e.c.Rows != count || e.c.Digest != digest {
			return nil, target.ErrReceipt
		}
		work, err := id.Work(plan.Entry{}, g, *e.c)
		if err != nil || work.Key.Descriptor != descriptor {
			return nil, target.ErrReceipt
		}
		done[key] = true
	}
	return done, rows.Err()
}

func (m *migration) publishTable(ctx context.Context, g load.Generation, t capture.Table) error {
	sum, err := artifact.Hash(t)
	if err != nil {
		return err
	}
	return m.sealTable(ctx, g, t, len(t.Chunks), sum, "DATA_LOADED")
}

func (m *migration) sealTable(ctx context.Context, g load.Generation, t capture.Table, count int, sum, state string) error {
	id := m.owner
	tx, err := m.control.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO TABLE_RECEIPTS
        (RUN_ID,TABLE_ID,GENERATION_NO,PHYSICAL_ID,CHUNK_QTY,ROW_QTY,MANIFEST_HASH) VALUES (?,?,?,?,?,?,?)`,
		id.RunID, t.ID, g.Number, g.PhysicalID, count, t.Rows, sum)); err != nil {
		return err
	}
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE TABLE_GENERATIONS SET LOAD_STATE=?
        WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND PHYSICAL_ID=? AND LOAD_STATE='LOADING'
        AND EXISTS (SELECT 1 FROM USER_OBJECTS WHERE OBJECT_ID=? AND OBJECT_TYPE='TABLE')`,
		state, id.RunID, t.ID, g.Number, g.PhysicalID, g.PhysicalID)); err != nil {
		return err
	}
	generationCheckpoint("dm_before_table_commit")
	if err := tx.Commit(); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

func (m *migration) Loaded(ctx context.Context, tables, chunks int, rows int64) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	id := m.owner
	err := exactlyOne(m.control.ExecContext(ctx, `UPDATE MIGRATION_JOBS SET JOB_STATE='DATA_LOADED'
        WHERE NAMESPACE_KEY=? AND OWNER_RUN_ID=? AND PLAN_HASH=? AND CAPTURE_HASH=? AND JOB_STATE='LOADING'
        AND NOT EXISTS (SELECT 1 FROM DDL_STEPS WHERE STEP_STATE<>'EXPECTED')
        AND ?=(SELECT COUNT(*) FROM TABLE_RECEIPTS WHERE RUN_ID=?)
        AND ?=(SELECT COALESCE(SUM(CHUNK_QTY),0) FROM TABLE_RECEIPTS WHERE RUN_ID=?)
        AND ?=(SELECT COALESCE(SUM(ROW_QTY),0) FROM TABLE_RECEIPTS WHERE RUN_ID=?)
        AND ?=(SELECT COUNT(*) FROM TABLE_GENERATIONS G JOIN USER_OBJECTS O ON O.OBJECT_ID=G.PHYSICAL_ID
            WHERE G.RUN_ID=? AND G.LOAD_STATE='DATA_LOADED' AND O.OBJECT_TYPE='TABLE')`,
		id.NamespaceKey, id.RunID, id.PlanHash, id.CaptureHash, tables, id.RunID, chunks, id.RunID, rows, id.RunID, tables, id.RunID))
	if err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}
