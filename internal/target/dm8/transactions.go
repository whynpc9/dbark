//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/contract"
)

// All identifiers below were generated internally for this fixture. Stamp
// each stage inside the statement, so a different session or transaction is
// detectable from native SQL even if two writes happen to be visible.
const stamp = "SESSID(), (SELECT TRX_ID FROM V$SESSIONS WHERE SESS_ID=SESSID())"

type store struct {
	*fixture
	batch   bool
	writeDB *sql.DB
	proxy   *faultproxy.Proxy
}

type transaction struct {
	*store
	c   *sql.Conn
	tx  *sql.Tx
	sid int64
	key target.Key
}

func (s store) Begin(ctx context.Context) (target.Tx[contract.Row], error) {
	c, id, err := s.pin(ctx, s.writeDB)
	if err != nil {
		return nil, err
	}
	tx, err := c.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		c.Close()
		return nil, err
	}
	return &transaction{store: &s, c: c, tx: tx, sid: id}, nil
}

func (s store) Read(ctx context.Context, id string) (target.Receipt, bool, error) {
	var r target.Receipt
	c, _, err := s.pin(ctx, s.db)
	if err != nil {
		return r, false, err
	}
	defer c.Close()
	var done int
	r.ID = id
	err = c.QueryRowContext(ctx, "SELECT SPEC, QTY, CHECKSUM_HEX, CASE WHEN FINISHED=1 AND CLAIM_SID=FINAL_SID AND CLAIM_XID=FINAL_XID THEN 1 ELSE 0 END FROM "+s.ledger+" WHERE CHUNK_KEY=?", id).
		Scan(&r.Descriptor, &r.Rows, &r.Digest, &done)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	r.EOF = done == 1
	return r, err == nil, err
}

func (s store) Rows(ctx context.Context, id string) ([]contract.Row, error) {
	rows, err := s.control.QueryContext(ctx, `SELECT D.SEQ_NO,D.PAYLOAD,CASE WHEN D.W_SID=L.CLAIM_SID AND D.W_XID=L.CLAIM_XID THEN 1 ELSE 0 END FROM `+
		s.data+" D LEFT JOIN "+s.ledger+" L ON D.CHUNK_KEY=L.CHUNK_KEY WHERE D.CHUNK_KEY=? ORDER BY D.SEQ_NO", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []contract.Row
	for rows.Next() {
		var r contract.Row
		var same int
		if err := rows.Scan(&r.Ordinal, &r.Text, &same); err != nil {
			return nil, err
		}
		if same != 1 {
			return nil, target.ErrReceipt
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func exactlyOne(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return target.ErrIncomplete
	}
	return nil
}

func (t *transaction) Claim(ctx context.Context, k target.Key) error {
	t.key = k
	err := exactlyOne(t.tx.ExecContext(ctx, "INSERT INTO "+t.ledger+
		" (CHUNK_KEY,SPEC,CLAIM_SID,CLAIM_XID) VALUES (?,?,"+stamp+")", k.ID, k.Descriptor))
	if code(err) == -6602 {
		return target.ErrClaimConflict
	}
	return err
}

func (t *transaction) Append(ctx context.Context, rows []contract.Row) (target.WriteStats, error) {
	var stats target.WriteStats
	query := "INSERT INTO " + t.data + " (CHUNK_KEY,SEQ_NO,PAYLOAD,W_SID,W_XID) VALUES (?,?,?," + stamp + ")"
	if t.batch {
		// The driver prepares this array internally. An explicit sql.Stmt
		// would reject the single array argument against three placeholders.
		args := make([][]any, len(rows))
		for i, r := range rows {
			args[i] = []any{t.key.ID, r.Ordinal, r.Text}
		}
		r, err := t.tx.ExecContext(ctx, query, args)
		if err != nil {
			// DM +121 is a partial batch warning, never a success.
			stats.Warning = code(err) == 121
			return stats, err
		}
		stats.Affected, err = r.RowsAffected()
		return stats, err
	}
	stmt, err := t.tx.PrepareContext(ctx, query)
	if err != nil {
		return stats, err
	}
	defer stmt.Close()
	for _, r := range rows {
		if err = exactlyOne(stmt.ExecContext(ctx, t.key.ID, r.Ordinal, r.Text)); err != nil {
			return stats, err
		}
		stats.Affected++
	}
	return stats, nil
}

func (t *transaction) Complete(ctx context.Context, r target.Receipt) error {
	return exactlyOne(t.tx.ExecContext(ctx, "UPDATE "+t.ledger+` SET QTY=?, CHECKSUM_HEX=?, FINISHED=1, FINAL_SID=SESSID(),
		FINAL_XID=(SELECT TRX_ID FROM V$SESSIONS WHERE SESS_ID=SESSID() AND AUTO_CMT='N')
		WHERE CHUNK_KEY=? AND SPEC=? AND FINISHED=0 AND CLAIM_SID=SESSID()
		AND CLAIM_XID=(SELECT TRX_ID FROM V$SESSIONS WHERE SESS_ID=SESSID() AND AUTO_CMT='N')
		AND ?=(SELECT COUNT(*) FROM `+t.data+` WHERE CHUNK_KEY=? AND W_SID=SESSID()
			AND W_XID=(SELECT TRX_ID FROM V$SESSIONS WHERE SESS_ID=SESSID()))`,
		r.Rows, r.Digest, r.ID, r.Descriptor, r.Rows, r.ID))
}

func (t *transaction) Commit() error {
	defer t.c.Close()
	if t.proxy != nil {
		if err := t.proxy.Arm(); err != nil {
			_ = t.tx.Rollback()
			return err
		}
	}
	return t.tx.Commit()
}

func (t *transaction) Rollback() error {
	defer t.c.Close()
	return t.tx.Rollback()
}

func (s store) WaitForClaim(ctx context.Context, owner target.Tx[contract.Row]) error {
	return s.wait(ctx, owner.(*transaction).sid, 0)
}

// Observe the lock edge on a third connection, without reading other SQL.
func (f *fixture) wait(ctx context.Context, holder, waiter int64) error {
	for {
		var count int
		err := f.control.QueryRowContext(ctx, `SELECT COUNT(*) FROM V$TRXWAIT W
			JOIN V$SESSIONS H ON W.WAIT_FOR_ID=H.TRX_ID
			JOIN V$SESSIONS S ON W.ID=S.TRX_ID
			WHERE H.SESS_ID=? AND S.USER_NAME=USER AND S.APPNAME='dbark_probe'
			AND (?=0 OR S.SESS_ID=?)`, holder, waiter, waiter).Scan(&count)
		if err != nil {
			return err
		}
		if count == 1 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s store) lost(ctx context.Context, prefix string) error {
	p, err := faultproxy.Start(ctx, s.endpoint.address)
	if err != nil {
		return err
	}
	defer p.Close()
	e := s.endpoint
	e.address = p.Address()
	db := e.pool()
	defer db.Close()
	faulty := s
	faulty.proxy, faulty.writeDB = p, db
	return contract.LostCommit(ctx, s, faulty, p.Dropped, prefix)
}

// A duplicate in the middle of a native array must surface an error and
// the final row must be absent before the enclosing transaction rolls back.
func (s store) stopOnError(ctx context.Context) (result error) {
	raw, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	t := raw.(*transaction)
	defer func() { result = errors.Join(result, t.Rollback()) }()
	if err = t.Claim(ctx, target.Key{ID: "reject", Descriptor: "v1"}); err != nil {
		return err
	}
	_, err = t.Append(ctx, []contract.Row{{Ordinal: 1, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 3, Text: "c"}})
	if code(err) != -6602 {
		return fmt.Errorf("unexpected duplicate outcome: %v", err)
	}
	var n int
	if err = t.tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+s.data+" WHERE CHUNK_KEY='reject' AND SEQ_NO=3").Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return target.ErrIncomplete
	}
	return nil
}
