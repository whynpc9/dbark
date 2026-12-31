package sqlprobe

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/contract"
)

// A relay, if installed, belongs only to the first writer. The competing
// transaction and all reconciliation reads dial the real server separately.
type store struct {
	*fixture
	multi     bool
	relay     *faultproxy.Proxy
	dropReply bool
	routed    atomic.Bool
	claimant  atomic.Int64
}

type transaction struct {
	ctx context.Context
	*store
	s       *session
	tx      *sql.Tx
	xid     int64
	key     target.Key
	warning func(context.Context, *sql.Tx) error
	fault   *faultproxy.Proxy
}

func (s *store) Begin(ctx context.Context) (target.Tx[contract.Row], error) {
	address := s.address
	var fault *faultproxy.Proxy
	if s.relay != nil && s.routed.CompareAndSwap(false, true) {
		address = s.relay.Address()
		if s.dropReply {
			fault = s.relay
		}
	}
	c, err := s.fresh(ctx, address)
	if err != nil {
		return nil, err
	}
	warn, err := s.engine.warnings(c.Conn)
	if err != nil {
		c.Close()
		return nil, err
	}
	tx, err := c.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		c.Close()
		return nil, err
	}
	t := &transaction{ctx: ctx, store: s, s: c, tx: tx, warning: warn, fault: fault}
	if err = t.stamp(ctx); err != nil {
		_ = t.Rollback()
		return nil, err
	}
	return t, nil
}

// Sample the backend session and transaction from inside the pinned
// transaction, including after inserts and before the commit fault.
func (t *transaction) stamp(ctx context.Context) error {
	var sid, xid int64
	if err := t.tx.QueryRowContext(ctx, t.txnID).Scan(&sid, &xid); err != nil {
		return err
	}
	if sid != t.s.sid || xid <= 0 || t.xid != 0 && t.xid != xid {
		return target.ErrReceipt
	}
	t.xid = xid
	return nil
}

func (t *transaction) check(ctx context.Context, r sql.Result, err error, want int64) error {
	if err = affected(r, err, want); err != nil {
		return err
	}
	return t.warning(ctx, t.tx)
}

func (t *transaction) Claim(ctx context.Context, k target.Key) error {
	if err := t.owns(ctx); err != nil {
		return err
	}
	t.key = k
	t.claimant.Store(t.s.sid)
	q := t.bind("INSERT INTO " + t.ledger + " (chunk_id,spec,claim_sid,claim_xid) VALUES (?,?,?,?)")
	r, err := t.tx.ExecContext(ctx, q, k.ID, k.Descriptor, t.s.sid, t.xid)
	if t.engine.unique(err) {
		return target.ErrClaimConflict
	}
	if err = t.check(ctx, r, err, 1); err != nil {
		return err
	}
	return t.stamp(ctx)
}

// The optional multi-row path uses one ordinary prepared INSERT, never a
// loader, file reader, client-side interpolation or independent transaction.
func (t *transaction) Append(ctx context.Context, rows []contract.Row) (target.WriteStats, error) {
	var stats target.WriteStats
	if err := t.owns(ctx); err != nil {
		return stats, err
	}
	width := 1
	if t.multi {
		width = len(rows)
	}
	q := "INSERT INTO " + t.data + " (chunk_id,seq_no,payload,w_sid,w_xid) VALUES " + tuples("(?,?,?,?,?)", width)
	stmt, err := t.tx.PrepareContext(ctx, t.bind(q))
	if err != nil {
		return stats, err
	}
	defer stmt.Close()
	for len(rows) > 0 {
		args := make([]any, 0, 5*width)
		for _, row := range rows[:width] {
			args = append(args, t.key.ID, row.Ordinal, row.Text, t.s.sid, t.xid)
		}
		r, err := stmt.ExecContext(ctx, args...)
		if err = t.check(ctx, r, err, int64(width)); err != nil {
			return stats, err
		}
		stats.Affected += int64(width)
		rows = rows[width:]
	}
	return stats, t.stamp(ctx)
}

func tuples(tuple string, n int) string { return strings.Repeat(tuple+",", n-1) + tuple }

func (t *transaction) Complete(ctx context.Context, receipt target.Receipt) error {
	if err := t.owns(ctx); err != nil {
		return err
	}
	q := t.bind("UPDATE " + t.ledger + ` SET qty=?,checksum_hex=?,finished=1,final_sid=?,final_xid=?
		 WHERE chunk_id=? AND spec=? AND finished=0 AND claim_sid=? AND claim_xid=?
		 AND ?=(SELECT COUNT(*) FROM ` + t.data + " WHERE chunk_id=? AND w_sid=? AND w_xid=?)")
	r, err := t.tx.ExecContext(ctx, q, receipt.Rows, receipt.Digest, t.s.sid, t.xid, receipt.ID, receipt.Descriptor,
		t.s.sid, t.xid, receipt.Rows, receipt.ID, t.s.sid, t.xid)
	if err = t.check(ctx, r, err, 1); err != nil {
		return err
	}
	return t.stamp(ctx)
}

func (t *transaction) Commit() error {
	defer t.s.Close()
	if err := t.owns(t.ctx); err != nil {
		_ = t.tx.Rollback()
		return errGuard
	}
	if t.fault != nil {
		if err := t.fault.Arm(); err != nil {
			_ = t.tx.Rollback()
			return err
		}
	}
	return t.tx.Commit()
}

func (t *transaction) Rollback() error {
	defer t.s.Close()
	return t.tx.Rollback()
}

func (s *store) Read(ctx context.Context, id string) (target.Receipt, bool, error) {
	var receipt target.Receipt
	c, err := s.fresh(ctx, s.address)
	if err != nil {
		return receipt, false, err
	}
	defer c.Close()
	var done int
	receipt.ID = id
	q := s.bind(`SELECT spec,qty,checksum_hex,CASE WHEN finished=1 AND claim_sid=final_sid AND claim_xid=final_xid
		THEN 1 ELSE 0 END FROM ` + s.ledger + " WHERE chunk_id=?")
	err = c.QueryRowContext(ctx, q, id).Scan(&receipt.Descriptor, &receipt.Rows, &receipt.Digest, &done)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, false, nil
	}
	receipt.EOF = done == 1
	return receipt, err == nil, err
}

func (s *store) Rows(ctx context.Context, id string) ([]contract.Row, error) {
	q := s.bind(`SELECT d.seq_no,d.payload,CASE WHEN l.claim_sid=d.w_sid AND l.claim_xid=d.w_xid THEN 1 ELSE 0 END FROM ` +
		s.data + " d LEFT JOIN " + s.ledger + " l ON l.chunk_id=d.chunk_id WHERE d.chunk_id=? ORDER BY d.seq_no")
	rows, err := s.control.QueryContext(ctx, q, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []contract.Row
	for rows.Next() {
		var r contract.Row
		var match int
		if err = rows.Scan(&r.Ordinal, &r.Text, &match); err != nil {
			return nil, err
		}
		if match != 1 {
			return nil, target.ErrReceipt
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func (s *store) WaitForClaim(ctx context.Context, owner target.Tx[contract.Row]) error {
	return s.waitFor(ctx, owner.(*transaction).s.sid, s.claimant.Load)
}

func (f *fixture) waitFor(ctx context.Context, holder int64, waiter func() int64) error {
	for {
		if id := waiter(); id > 0 && id != holder {
			var n int
			if err := f.control.QueryRowContext(ctx, f.wait, id, holder).Scan(&n); err != nil {
				return err
			}
			if n == 1 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *store) throughProxy(ctx context.Context, prefix string, drop, commit bool) error {
	p, err := faultproxy.Start(ctx, s.address)
	if err != nil {
		return err
	}
	defer p.Close()
	faulty := &store{fixture: s.fixture, multi: s.multi, relay: p, dropReply: drop}
	if drop {
		return contract.LostCommit(ctx, s, faulty, p.Dropped, prefix)
	}
	return contract.Serialization(ctx, faulty, prefix, commit)
}

// Induce a real server warning inside a transaction and require our guard
// to reject the write even when no driver error was returned.
func (f *fixture) rejectWarning(ctx context.Context) (result error) {
	s := &store{fixture: f}
	raw, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	t := raw.(*transaction)
	defer func() { result = errors.Join(result, t.Rollback()) }()
	if _, err = t.tx.ExecContext(ctx, strings.ReplaceAll(f.warningSQL, "{table}", f.values)); err != nil {
		return err
	}
	if err = t.warning(ctx, t.tx); !errors.Is(err, target.ErrIncomplete) {
		return errors.Join(errValue, err)
	}
	return nil
}
