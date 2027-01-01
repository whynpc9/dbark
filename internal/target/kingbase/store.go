//go:build kingbasees

package kingbase

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/kbdriver"
	"github.com/whynpc9/dbark/internal/value"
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
}

const receiptFields = `chunk_id,descriptor,run_id,table_id,generation_no,physical_id,row_qty,data_digest,completed,
 claim_pid=final_pid AND claim_xid=final_xid AND claim_pid>0 AND claim_xid>0`

type receipt struct {
	target.Receipt
	generation load.Generation
	run        string
}

func (r *receipt) scan(row interface{ Scan(...any) error }) error {
	var same bool
	g := &r.generation
	if err := row.Scan(&r.ID, &r.Descriptor, &r.run, &g.TableID, &g.Number, &g.PhysicalID, &r.Rows, &r.Digest, &r.EOF, &same); err != nil {
		return err
	}
	if !same || !r.EOF || r.Rows < 0 || len(r.Digest) != 64 {
		return target.ErrReceipt
	}
	return nil
}

func (r receipt) matches(run string, w load.Work) bool {
	return r.run == run && r.generation == w.Generation && r.Key == w.Key && r.Digest == w.Chunk.Digest && r.Rows == w.Chunk.Rows
}

func (s *chunkStore) validate(ctx context.Context, q reader) error {
	if err := s.owns(ctx, q); err != nil {
		return err
	}
	schema, hash, err := s.catalog(ctx, q, s.binding.Rules)
	if err != nil {
		return err
	}
	w := s.work
	if hash != s.binding.ControlHash || schema[w.Entry.PhysicalName()].OID != w.Generation.PhysicalID {
		return artifact.ErrInvalid
	}
	status, err := s.job(ctx, q, s.binding.Identity, hash, schema)
	if err != nil || status != "LOADING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return nil
}

// This read is intentionally separate from the transaction that will claim
// the key. An absent row never bypasses the unique INSERT.
func (s *chunkStore) Read(ctx context.Context, id string) (target.Receipt, bool, error) {
	var r receipt
	if id != s.work.Key.ID {
		return target.Receipt{}, false, target.ErrReceipt
	}
	c, err := s.fresh(ctx, s.address)
	if err != nil {
		return target.Receipt{}, false, err
	}
	defer c.Close()
	if err := s.validate(ctx, c); err != nil {
		return target.Receipt{}, false, err
	}
	err = r.scan(c.QueryRowContext(ctx, "SELECT "+receiptFields+" FROM "+s.table(chunks)+" WHERE chunk_id=$1", id))
	if errors.Is(err, sql.ErrNoRows) {
		return target.Receipt{}, false, c.clean()
	}
	if err != nil {
		return target.Receipt{}, false, err
	}
	if !r.matches(s.binding.RunID, s.work) {
		return target.Receipt{}, true, target.ErrReceipt
	}
	return r.Receipt, true, c.clean()
}

func (s *chunkStore) Begin(ctx context.Context) (target.Tx[capture.Row], error) {
	return s.begin(ctx, s.address)
}

func (s *chunkStore) begin(ctx context.Context, address string) (*chunkTx, error) {
	c, err := s.fresh(ctx, address)
	if err != nil {
		return nil, err
	}
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		c.Close()
		return nil, err
	}
	t := &chunkTx{chunkStore: s, session: c, tx: tx}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock_shared($1::int,3)", s.control.scope); err == nil {
		// Keep the target and receipt identities stable from inspection through
		// commit. Concurrent row writers are compatible with these locks.
		_, err = tx.ExecContext(ctx, "LOCK TABLE "+s.work.Entry.TargetName+","+s.table(chunks)+","+s.table(jobs)+" IN ROW EXCLUSIVE MODE")
	}
	if err == nil {
		err = s.validate(ctx, tx)
	}
	if err == nil {
		err = c.clean()
	}
	if err != nil {
		return nil, errors.Join(err, t.Rollback())
	}
	return t, nil
}

func (t *chunkTx) Claim(ctx context.Context, key target.Key) error {
	if key != t.work.Key {
		return target.ErrReceipt
	}
	g := t.work.Generation
	err := one(t.tx.ExecContext(ctx, "INSERT INTO "+t.table(chunks)+` VALUES ($1,$2,$3,$4,$5,$6,0,'',false,pg_backend_pid(),txid_current(),0,0)`,
		key.ID, key.Descriptor, t.binding.RunID, g.TableID, g.Number, g.PhysicalID))
	if kbdriver.SQLState(err) == "23505" {
		return target.ErrClaimConflict
	}
	if err != nil {
		return err
	}
	return t.session.clean()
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
	columns := t.work.Entry.Physical().Columns
	for _, row := range rows {
		if len(row) != len(t.work.Entry.Columns) {
			return stats, target.ErrIncomplete
		}
		args := make([]any, 0, len(row))
		for i, v := range row {
			if !t.work.Entry.Writable(t.work.Entry.Columns[i].Ordinal) {
				continue
			}
			switch x := v.(type) {
			case []byte:
				v = hex.EncodeToString(x)
			case time.Time:
				text, err := value.CivilText(columns[i].Type, x)
				if err != nil {
					return stats, err
				}
				v = text
			}
			args = append(args, v)
		}
		if err := one(t.stmt.ExecContext(ctx, args...)); err != nil {
			return stats, err
		}
		if err := t.session.clean(); err != nil {
			return stats, err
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
	err := one(t.tx.ExecContext(ctx, "UPDATE "+t.table(chunks)+` SET row_qty=$1,data_digest=$2,completed=true,
 final_pid=pg_backend_pid(),final_xid=txid_current()
 WHERE chunk_id=$3 AND descriptor=$4 AND run_id=$5 AND NOT completed
 AND claim_pid=pg_backend_pid() AND claim_xid=txid_current()`, r.Rows, r.Digest, r.ID, r.Descriptor, t.binding.RunID))
	return errors.Join(err, t.session.clean())
}

func (t *chunkTx) Commit() error {
	defer t.session.Close()
	if err := t.tx.Commit(); err != nil {
		return err
	}
	return t.session.clean()
}

func (t *chunkTx) Rollback() error {
	defer t.session.Close()
	return t.tx.Rollback()
}
