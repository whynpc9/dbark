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
	return m.publishTable(ctx, g, t)
}

func (m *migration) checkChunks(ctx context.Context, g load.Generation, t capture.Table) error {
	id := m.owner
	remaining := make(map[string]capture.Chunk, len(t.Chunks))
	for _, chunk := range t.Chunks {
		remaining[chunk.ID] = chunk
	}
	rows, err := m.control.QueryContext(ctx, `SELECT CHUNK_ID,DESCRIPTOR_HASH,COALESCE(ROW_QTY,-1),COALESCE(DATA_DIGEST,'-'),
        CASE WHEN COMPLETED=1 AND CLAIM_SID=FINAL_SID AND CLAIM_XID=FINAL_XID
            AND PLAN_HASH=? AND CAPTURE_HASH=? AND PHYSICAL_ID=? THEN 1 ELSE 0 END
        FROM CHUNK_RECEIPTS WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=?`,
		id.PlanHash, id.CaptureHash, g.PhysicalID, id.RunID, t.ID, g.Number)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, descriptor, digest string
		var count int64
		var valid int
		if err := rows.Scan(&key, &descriptor, &count, &digest, &valid); err != nil {
			return err
		}
		c, ok := remaining[key]
		if !ok || valid != 1 || c.Rows != count || c.Digest != digest {
			return target.ErrReceipt
		}
		work, err := id.Work(plan.Entry{}, g, c)
		if err != nil || work.Key.Descriptor != descriptor {
			return target.ErrReceipt
		}
		delete(remaining, key)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(remaining) != 0 {
		return target.ErrReceipt
	}
	return nil
}

func (m *migration) publishTable(ctx context.Context, g load.Generation, t capture.Table) error {
	id := m.owner
	sum, err := artifact.Hash(t)
	if err != nil {
		return err
	}
	tx, err := m.control.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO TABLE_RECEIPTS
        (RUN_ID,TABLE_ID,GENERATION_NO,PHYSICAL_ID,CHUNK_QTY,ROW_QTY,MANIFEST_HASH) VALUES (?,?,?,?,?,?,?)`,
		id.RunID, t.ID, g.Number, g.PhysicalID, len(t.Chunks), t.Rows, sum)); err != nil {
		return err
	}
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE TABLE_GENERATIONS SET LOAD_STATE='DATA_LOADED'
        WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND PHYSICAL_ID=? AND LOAD_STATE='LOADING'
        AND EXISTS (SELECT 1 FROM USER_OBJECTS WHERE OBJECT_ID=? AND OBJECT_TYPE='TABLE')`,
		id.RunID, t.ID, g.Number, g.PhysicalID, g.PhysicalID)); err != nil {
		return err
	}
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
        AND ?=(SELECT COUNT(*) FROM TABLE_RECEIPTS WHERE RUN_ID=?)
        AND ?=(SELECT SUM(CHUNK_QTY) FROM TABLE_RECEIPTS WHERE RUN_ID=?)
        AND ?=(SELECT SUM(ROW_QTY) FROM TABLE_RECEIPTS WHERE RUN_ID=?)
        AND ?=(SELECT COUNT(*) FROM TABLE_GENERATIONS G JOIN USER_OBJECTS O ON O.OBJECT_ID=G.PHYSICAL_ID
            WHERE G.RUN_ID=? AND G.LOAD_STATE='DATA_LOADED' AND O.OBJECT_TYPE='TABLE')`,
		id.NamespaceKey, id.RunID, id.PlanHash, id.CaptureHash, tables, id.RunID, chunks, id.RunID, rows, id.RunID, tables, id.RunID))
	if err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}
