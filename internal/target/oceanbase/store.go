//go:build oceanbase

package oceanbase

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/obdriver"
	"github.com/whynpc9/dbark/internal/target/receipts"
)

type chunkStore struct {
	*migration
	work load.Work
}

type chunkTx struct {
	*chunkStore
	session *session
	tx      *sql.Tx
	stmt    *sql.Stmt
	slot    int
	xid     int64
}

func (s *chunkStore) validate(ctx context.Context, q reader) error {
	if err := s.owns(ctx, q); err != nil {
		return err
	}
	actual, err := s.catalog(ctx, q)
	if err != nil {
		return err
	}
	w, b := s.work, s.binding
	r := actual[w.Entry.PhysicalName()]
	if actual.controls() != b.ControlHash || r.OID != w.Generation.PhysicalID || len(r.Foreign) != 0 {
		return artifact.ErrInvalid
	}
	state, err := s.job(ctx, q, b.Identity, b.ControlHash)
	if err != nil || state != "LOADING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	var confirmed int
	err = q.QueryRowContext(ctx, strong+"COUNT(*) FROM "+s.table(steps)+" d JOIN "+s.table(generations)+` g ON d.step_id=g.table_id AND d.run_id=g.run_id AND d.physical_id=g.physical_id
		WHERE d.step_id=? AND d.run_id=? AND d.physical_id=? AND d.shape_hash=? AND d.step_state='EXPECTED' AND g.generation_no=?`,
		w.Generation.TableID, b.RunID, r.OID, r.base(), w.Generation.Number).Scan(&confirmed)
	if err != nil || confirmed != 1 {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return nil
}

func (s *chunkStore) Read(ctx context.Context, id string) (target.Receipt, bool, error) {
	if id != s.work.Key.ID {
		return target.Receipt{}, false, target.ErrReceipt
	}
	c, err := s.fresh(ctx, s.address)
	if err != nil {
		return target.Receipt{}, false, err
	}
	defer c.Close()
	return s.read(ctx, c, id)
}

func (s *chunkStore) read(ctx context.Context, c *session, id string) (target.Receipt, bool, error) {
	if err := s.validate(ctx, c); err != nil {
		return target.Receipt{}, false, err
	}
	var r receipts.Chunk
	err := r.Scan(c.QueryRowContext(ctx, strong+receipts.Fields+" FROM "+s.table(chunks)+" WHERE chunk_id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return target.Receipt{}, false, nil
	}
	if err != nil {
		return target.Receipt{}, false, err
	}
	if !r.Matches(s.binding.RunID, s.work) {
		return target.Receipt{}, true, target.ErrReceipt
	}
	return r.Receipt, true, nil
}

func (s *chunkStore) Begin(ctx context.Context) (target.Tx[capture.Row], error) {
	return s.begin(ctx, s.address)
}

func (s *chunkStore) begin(ctx context.Context, address string) (*chunkTx, error) {
	var slot int
	select {
	case slot = <-s.slots:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c, err := s.fresh(ctx, address)
	if err != nil {
		s.slots <- slot
		return nil, err
	}
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		c.Close()
		s.slots <- slot
		return nil, err
	}
	t := &chunkTx{chunkStore: s, session: c, tx: tx, slot: slot}
	var locked int
	err = tx.QueryRowContext(ctx, strong+"slot_id FROM "+s.table(workers)+" WHERE slot_id=? FOR UPDATE", slot).Scan(&locked)
	if err != nil || locked != slot {
		return nil, errors.Join(load.ErrGuard, err, t.Rollback())
	}
	// Re-check the previous controller after taking the transaction lock.
	// A writer stalled before locking cannot outlive a controller change.
	if err := s.validate(ctx, tx); err != nil {
		return nil, errors.Join(err, t.Rollback())
	}
	if t.xid, err = t.transaction(ctx); err != nil {
		return nil, errors.Join(err, t.Rollback())
	}
	return t, nil
}

func (t *chunkTx) transaction(ctx context.Context) (int64, error) {
	var xid int64
	err := t.tx.QueryRowContext(ctx, strong+`TX_ID FROM oceanbase.GV$OB_TRANSACTION_SCHEDULERS
		WHERE SESSION_ID=CONNECTION_ID() AND SESSION_ID=? AND STATE='EXPLICIT_ACTIVE' AND ISOLATION_LEVEL='READ COMMITTED'`, t.session.sid).Scan(&xid)
	if err != nil || xid <= 0 {
		return 0, errors.Join(target.ErrIncomplete, err)
	}
	return xid, nil
}

func (t *chunkTx) Claim(ctx context.Context, key target.Key) error {
	if key != t.work.Key {
		return target.ErrReceipt
	}
	g := t.work.Generation
	err := one(ctx, t.tx, "INSERT INTO "+t.table(chunks)+" VALUES (?,?,?,?,?,?,0,'',0,?,?,0,0)", key.ID, key.Descriptor, t.binding.RunID, g.TableID, g.Number, g.PhysicalID, t.session.sid, t.xid)
	if obdriver.IsError(err, 1062) {
		return target.ErrClaimConflict
	}
	return err
}

const offsetLayout = "2006-01-02T15:04:05.0000000-07:00"

func bind(c catalog.Column, v any) any {
	if c.Postgres != nil {
		if c.Type == "timestamptz" && v != nil {
			return strings.TrimSuffix(v.(string), "+00")
		}
		return v
	}
	if x, ok := v.(time.Time); ok {
		switch c.Type {
		case "datetimeoffset":
			return x.Format(offsetLayout)
		case "time":
			return x.Format(time.TimeOnly + ".999999")
		case "date":
			return x.Format(time.DateOnly)
		default:
			return x.Format(time.DateTime + ".999999")
		}
	}
	return v
}

func (t *chunkTx) Append(ctx context.Context, rows []capture.Row) (target.WriteStats, error) {
	var stats target.WriteStats
	if t.stmt == nil {
		stmt, err := t.tx.PrepareContext(ctx, t.work.Entry.InsertSQL())
		if err != nil {
			return stats, err
		}
		t.stmt = stmt
	}
	for _, row := range rows {
		if len(row) != len(t.work.Entry.Columns) {
			return stats, target.ErrIncomplete
		}
		args := make([]any, 0, len(row))
		for i, c := range t.work.Entry.Columns {
			if t.work.Entry.Writable(c.Ordinal) {
				args = append(args, bind(c, row[i]))
			}
		}
		result, err := t.stmt.ExecContext(ctx, args...)
		if err != nil {
			return stats, err
		}
		// Any subsequent SQL could clear the diagnostics, even SELECT 1.
		if err := obdriver.Warnings(ctx, t.tx); err != nil {
			return stats, err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return stats, errors.Join(target.ErrIncomplete, err)
		}
		stats.Affected++
	}
	return stats, nil
}

func (t *chunkTx) Complete(ctx context.Context, r target.Receipt) error {
	if r.Key != t.work.Key || !r.EOF || r.Rows != t.work.Chunk.Rows || r.Digest != t.work.Chunk.Digest {
		return target.ErrReceipt
	}
	if err := t.owns(ctx, t.tx); err != nil {
		return err
	}
	xid, err := t.transaction(ctx)
	if err != nil || xid != t.xid {
		return errors.Join(target.ErrIncomplete, err)
	}
	return one(ctx, t.tx, "UPDATE "+t.table(chunks)+` SET row_qty=?,data_digest=?,completed=1,final_pid=?,final_xid=?
		WHERE chunk_id=? AND descriptor=? AND run_id=? AND completed=0 AND claim_pid=? AND claim_xid=?`,
		r.Rows, r.Digest, t.session.sid, xid, r.ID, r.Descriptor, t.binding.RunID, t.session.sid, xid)
}

func (t *chunkTx) retire()         { t.session.Close(); t.slots <- t.slot }
func (t *chunkTx) Commit() error   { defer t.retire(); return t.tx.Commit() }
func (t *chunkTx) Rollback() error { defer t.retire(); return t.tx.Rollback() }
