//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

type chunkStore struct {
	*migration
	work load.Work
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *chunkStore) verify(ctx context.Context, q rowQuerier) error {
	id, g := s.owner, s.work.Generation
	var matched int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM MIGRATION_JOBS J
        JOIN TABLE_GENERATIONS G ON G.RUN_ID=J.OWNER_RUN_ID
        JOIN USER_OBJECTS O ON O.OBJECT_ID=G.PHYSICAL_ID
        WHERE J.NAMESPACE_KEY=? AND J.OWNER_RUN_ID=? AND J.PLAN_HASH=? AND J.CAPTURE_HASH=?
        AND J.TARGET_IDENTITY=? AND J.EPOCH_HASH=? AND J.JOB_STATE='LOADING'
        AND G.TABLE_ID=? AND G.GENERATION_NO=? AND G.PHYSICAL_ID=? AND G.SHAPE_HASH=? AND G.LOAD_STATE='LOADING'
        AND O.OBJECT_NAME=? AND O.OBJECT_TYPE='TABLE'`, id.NamespaceKey, id.RunID, id.PlanHash, id.CaptureHash,
		id.TargetIdentity, id.EpochHash, g.TableID, g.Number, g.PhysicalID, s.work.Entry.Fingerprint, s.work.Entry.PhysicalName()).Scan(&matched)
	if err != nil {
		return err
	}
	if matched != 1 {
		return artifact.ErrInvalid
	}
	return nil
}

func (s *chunkStore) Read(ctx context.Context, key string) (target.Receipt, bool, error) {
	var r target.Receipt
	c, _, err := s.pin(ctx, s.db)
	if err != nil {
		return r, false, err
	}
	defer c.Close()
	if err := s.verify(ctx, c); err != nil {
		return r, false, err
	}
	id, g := s.owner, s.work.Generation
	var owner string
	var valid int
	err = c.QueryRowContext(ctx, `SELECT RUN_ID,CHUNK_ID,DESCRIPTOR_HASH,COALESCE(ROW_QTY,-1),COALESCE(DATA_DIGEST,'-'),
        CASE WHEN COMPLETED=1 AND CLAIM_SID=FINAL_SID AND CLAIM_XID=FINAL_XID
        AND PHYSICAL_ID=? AND PLAN_HASH=? AND CAPTURE_HASH=? THEN 1 ELSE 0 END
        FROM CHUNK_RECEIPTS WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND CHUNK_ID=?`,
		g.PhysicalID, id.PlanHash, id.CaptureHash, id.RunID, g.TableID, g.Number, key).Scan(&owner, &r.ID, &r.Descriptor, &r.Rows, &r.Digest, &valid)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	r.EOF = valid == 1 && owner == id.RunID && r.Rows == s.work.Chunk.Rows && r.Digest == s.work.Chunk.Digest
	return r, err == nil, err
}

type chunkTx struct {
	*chunkStore
	conn       *sql.Conn
	tx         *sql.Tx
	stmt       *sql.Stmt
	projection *writeCheck
	writable   []int
}

func (s *chunkStore) Begin(ctx context.Context) (target.Tx[capture.Row], error) {
	return s.begin(ctx, s.db)
}

func (s *chunkStore) begin(ctx context.Context, db *sql.DB) (*chunkTx, error) {
	c, _, err := s.pin(ctx, db)
	if err != nil {
		return nil, err
	}
	t := &chunkTx{chunkStore: s, conn: c}
	// Join the writer set before the last controller check. A delayed
	// worker cannot start writing after its controller has disappeared,
	// even if a new controller has already checked for old transactions.
	if requestLock(ctx, c, 2*s.base.schema+1, 4, 0) != nil {
		c.Close()
		return nil, load.ErrGuard
	}
	if err := s.Check(ctx); err != nil {
		return nil, errors.Join(err, t.retire())
	}
	// The switch is session-scoped. Never change it through the pool
	// or between the unique claim and its receipt in the transaction.
	if s.work.Entry.Counter != nil {
		if _, err = c.ExecContext(ctx, "SET IDENTITY_INSERT "+s.work.Entry.TargetName+" ON"); err != nil {
			return nil, errors.Join(err, t.retire())
		}
	}
	tx, err := c.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, errors.Join(err, t.retire())
	}
	t.tx = tx
	// Unordered batches have no range predicate. Check the complete
	// stored projection independently before publishing the stage.
	if s.owner.Rules == plan.TransformRules && s.work.Entry.Direct == nil && !s.work.Entry.Spool {
		t.projection, err = newWriteCheck(s.work.Entry)
		if err != nil {
			return nil, errors.Join(err, t.Rollback())
		}
	}
	return t, nil
}

func (t *chunkTx) Claim(ctx context.Context, key target.Key) error {
	if err := t.verify(ctx, t.tx); err != nil {
		return err
	}
	id, g := t.owner, t.work.Generation
	err := exactlyOne(t.tx.ExecContext(ctx, `INSERT INTO CHUNK_RECEIPTS
        (RUN_ID,TABLE_ID,GENERATION_NO,CHUNK_ID,PHYSICAL_ID,PLAN_HASH,CAPTURE_HASH,DESCRIPTOR_HASH,CLAIM_SID,CLAIM_XID)
        VALUES (?,?,?,?,?,?,?,?,`+stamp+")", id.RunID, g.TableID, g.Number, key.ID, g.PhysicalID, id.PlanHash, id.CaptureHash, key.Descriptor))
	if code(err) == -6602 {
		return target.ErrClaimConflict
	}
	return err
}

func insertSQL(o plan.Entry) string {
	var fields, params []string
	for _, c := range o.Physical().Columns {
		if !o.Writable(c.Ordinal) {
			continue
		}
		fields = append(fields, quoteColumn(c.Name))
		bind := "?"
		switch c.Type {
		case "decimal", "numeric", "money", "smallmoney":
			bind = fmt.Sprintf("CAST(? AS DECIMAL(%d,%d))", c.Precision, c.Scale)
		case "date":
			bind = "CAST(? AS DATE)"
		case "time":
			bind = fmt.Sprintf("CAST(? AS TIME(%d))", min(c.Scale, 6))
		case "datetime", "smalldatetime", "datetime2":
			bind = "TO_TIMESTAMP(?,'YYYY-MM-DD HH24:MI:SS.FF7')"
		case "datetimeoffset":
			bind = "TO_TIMESTAMP_TZ(?,'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM')"
		}
		params = append(params, bind)
	}
	return "INSERT INTO " + o.TargetName + " (" + strings.Join(fields, ",") + ") VALUES (" + strings.Join(params, ",") + ")"
}

func (t *chunkTx) Append(ctx context.Context, rows []capture.Row) (target.WriteStats, error) {
	var stats target.WriteStats
	if t.stmt == nil {
		stmt, err := t.tx.PrepareContext(ctx, insertSQL(t.work.Entry))
		if err != nil {
			return stats, err
		}
		t.stmt = stmt
		for i, c := range t.work.Entry.Columns {
			if t.work.Entry.Writable(c.Ordinal) {
				t.writable = append(t.writable, i)
			}
		}
	}
	args := make([]any, len(t.writable))
	for _, row := range rows {
		if t.projection != nil {
			if err := t.projection.add(row); err != nil {
				return stats, err
			}
		}
		for j, i := range t.writable {
			args[j] = bindValue(t.work.Entry.Columns[i].Type, row[i])
		}
		if err := exactlyOne(t.stmt.ExecContext(ctx, args...)); err != nil {
			return stats, err
		}
		stats.Affected++
	}
	return stats, nil
}

func (t *chunkTx) Complete(ctx context.Context, r target.Receipt) error {
	if t.stmt != nil {
		if err := t.stmt.Close(); err != nil {
			return err
		}
	}
	if r.Rows != t.work.Chunk.Rows || r.Digest != t.work.Chunk.Digest {
		return target.ErrReceipt
	}
	if t.projection != nil {
		if err := t.projection.check(ctx, t.tx, t.work.Entry, t.work.Chunk); err != nil {
			return err
		}
	}
	if err := t.Check(ctx); err != nil {
		return err
	}
	if err := t.verify(ctx, t.tx); err != nil {
		return err
	}
	g := t.work.Generation
	return exactlyOne(t.tx.ExecContext(ctx, `UPDATE CHUNK_RECEIPTS SET COMPLETED=1,ROW_QTY=?,DATA_DIGEST=?,
        FINAL_SID=SESSID(),FINAL_XID=(SELECT TRX_ID FROM V$SESSIONS WHERE SESS_ID=SESSID() AND AUTO_CMT='N')
        WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND CHUNK_ID=? AND DESCRIPTOR_HASH=?
        AND COMPLETED=0 AND CLAIM_SID=SESSID()
        AND CLAIM_XID=(SELECT TRX_ID FROM V$SESSIONS WHERE SESS_ID=SESSID() AND AUTO_CMT='N')`,
		r.Rows, r.Digest, t.owner.RunID, g.TableID, g.Number, r.ID, r.Descriptor))
}

// Even cancellation must try OFF on the same physical session. If that
// cannot be confirmed, discard the connection instead of recycling it.
func (t *chunkTx) retire() error {
	defer t.conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if t.work.Entry.Counter != nil {
		if _, err := t.conn.ExecContext(ctx, "SET IDENTITY_INSERT "+t.work.Entry.TargetName+" OFF"); err != nil {
			_ = t.conn.Raw(func(any) error { return driver.ErrBadConn })
			return errors.Join(load.ErrUnknown, err)
		}
	}
	if err := unlock(ctx, t.conn, 2*t.base.schema+1); err != nil {
		_ = t.conn.Raw(func(any) error { return driver.ErrBadConn })
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

func (t *chunkTx) Commit() error {
	if err := t.tx.Commit(); err != nil {
		return t.discard(err)
	}
	if err := t.retire(); err != nil {
		return err
	}
	if t.work.Entry.Direct != nil {
		generationCheckpoint("after_direct_batch")
	}
	return nil
}

func (t *chunkTx) Rollback() error {
	// ErrTxDone can mean database/sql is still rolling back after
	// cancellation. Only a confirmed rollback may explicitly unlock.
	if err := t.tx.Rollback(); err != nil {
		return t.discard(err)
	}
	return t.retire()
}

// Never release a writer lock explicitly on a connection with an
// ambiguous transaction. The server releases it when the session dies.
func (t *chunkTx) discard(err error) error {
	_ = t.conn.Raw(func(any) error { return driver.ErrBadConn })
	return errors.Join(load.ErrUnknown, err, t.conn.Close())
}
