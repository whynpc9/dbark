//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"gitee.com/chunanyong/dm"

	"github.com/whynpc9/dbark/internal/prog/difftest"
)

func (t *programTrial) markerName() string {
	if t.contract.Trigger != nil {
		return t.contract.Trigger.Marker
	}
	return t.contract.Procedure.Marker
}

func (t *programTrial) marker() string {
	return ident(t.box.user) + "." + ident(t.markerName())
}

func (t *programTrial) begin(ctx context.Context) (*sql.Tx, error) {
	return t.box.conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

// Split fixture loading from the call. Rolling back a procedure must leave
// the same baseline as rolling it back on the source twin.
func (t *programTrial) procedure(ctx context.Context, c difftest.Call) (out difftest.Outcome, err error) {
	if err := t.Begin(ctx); err != nil {
		return out, err
	}
	if len(c.Rows) != len(t.contract.Tables) {
		return out, difftest.ErrObservation
	}
	paused := t.seedTriggers(c)
	var tx *sql.Tx
	discard := false
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), difftest.CallTimeout)
		defer cancel()
		if tx != nil {
			if e := tx.Rollback(); e != nil && !errors.Is(e, sql.ErrTxDone) && !discard {
				err = errors.Join(err, e)
				discard = true
			}
		}
		if len(paused) > 0 {
			// Setup or reactivation failed. Its DDL reply may have
			// been lost. Reopen the same sandbox before inspecting
			// and re-enabling the original physical triggers.
			if e := t.reconnect(clean); e != nil {
				err = errors.Join(err, e)
				return
			}
			discard = false
			if e := t.activation(clean, paused, true); e != nil {
				err = errors.Join(err, e)
				return
			}
		}
		err = errors.Join(err, t.resetProcedure(clean, discard))
	}()
	if len(paused) > 0 {
		if err := t.activation(ctx, paused, false); err != nil {
			return out, err
		}
	}
	if tx, err = t.begin(ctx); err != nil {
		return out, err
	}
	setup := func(err error) error {
		if out.Setup = programFailure(err); out.Setup == nil {
			if out.Setup = t.warning(); out.Setup == nil {
				return err
			}
		}
		discard = true
		return nil
	}
	for i, o := range t.contract.Tables {
		if err := t.fill(ctx, tx, o, c.Rows[i]); err != nil {
			return out, setup(err)
		}
	}
	e := &difftest.Effects{Isolation: difftest.Reset}
	if e.Before, err = t.snapshot(ctx, tx, &out); err != nil {
		return out, setup(err)
	}
	v := t.variables(c)
	if out.Arguments, err = t.echo(ctx, tx, v, len(c.Arguments)); err != nil {
		return out, setup(err)
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	tx = nil
	if len(paused) > 0 {
		if err := t.activation(ctx, paused, true); err != nil {
			return out, err
		}
		paused = nil
	}
	if tx, err = t.begin(ctx); err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+t.marker()+" VALUES(1)"); err != nil {
		return out, err
	}
	r := difftest.Result{Procedure: e}
	call, cancel := context.WithTimeout(ctx, difftest.CallTimeout)
	defer cancel()
	if tr := t.contract.Trigger; tr != nil {
		err = difftest.ExecuteDML(c.DML, e, func(d difftest.DML) (int64, error) { return t.triggerDML(call, tx, tr, d) })
	} else {
		err = t.invoke(call, tx, v, e)
	}
	switch {
	case ctx.Err() == nil && call.Err() != nil:
		discard = true
		out.Results = []difftest.Result{{Timeout: true}}
		return out, nil
	case t.warning() != nil:
		// A disconnected session has no trustworthy transaction witness.
		discard = true
		out.Results = []difftest.Result{{Invalid: true}}
		return out, nil
	case err == nil:
	case errors.Is(err, difftest.ErrObservation), errors.Is(err, difftest.ErrDML):
		r.Invalid = true
	default:
		if r.Failure = programProcedureFailure(err); r.Failure == nil {
			return out, err
		}
		e.RowCount, e.Out = nil, nil
	}
	before, err := t.measure(ctx, tx, &e.After)
	if err != nil {
		return out, err
	}
	if err := tx.Rollback(); err != nil {
		return out, err
	}
	if tx, err = t.begin(ctx); err != nil {
		return out, err
	}
	after, err := t.measure(ctx, tx, &e.Durable)
	if err != nil {
		return out, err
	}
	if e.Transaction, err = difftest.Transaction(before, after); err != nil {
		return out, err
	}
	out.Results = []difftest.Result{r}
	return out, nil
}

func (t *programTrial) measure(ctx context.Context, tx *sql.Tx, state *[]difftest.Digest) (int64, error) {
	var n int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+t.marker()).Scan(&n); err != nil {
		return 0, err
	}
	s, err := t.snapshot(ctx, tx, nil)
	*state = s
	return n, err
}

func (t *programTrial) snapshot(ctx context.Context, tx *sql.Tx, keep *difftest.Outcome) ([]difftest.Digest, error) {
	var result []difftest.Digest
	for _, o := range t.contract.Tables {
		var n int64
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+t.table(o)).Scan(&n); err != nil {
			return nil, err
		}
		rows, err := t.tableRows(ctx, tx, o)
		if err != nil {
			return nil, err
		}
		d, saved, err := difftest.ReadTable(o, n, rows, programScan, keep != nil)
		if err != nil {
			return nil, err
		}
		result = append(result, d)
		if keep != nil {
			keep.Rows = append(keep.Rows, saved)
		}
	}
	return result, nil
}

func (t *programTrial) invoke(ctx context.Context, tx *sql.Tx, v programVariables, e *difftest.Effects) error {
	trailer := difftest.Trailer()
	var outputs []difftest.Field
	var cols []string
	cols = append(cols, "SQL%ROWCOUNT AS "+ident(trailer))
	for i, f := range t.contract.Parameters {
		if f.Output {
			outputs = append(outputs, f)
			cols = append(cols, programRead(f, "DBARK_A"+strconv.Itoa(i)))
		}
	}
	q := v.block("BEGIN " + ident(t.box.user) + "." + ident(t.contract.Target) + v.list() + "; SELECT " + strings.Join(cols, ",") + "; END;")
	rows, err := tx.QueryContext(ctx, q, v.args...)
	if err != nil {
		return err
	}
	return difftest.ReadProcedure(rows, trailer, e, programColumn, func(rows *sql.Rows) error {
		var count sql.NullInt64
		raw, dest := make([]any, len(outputs)), make([]any, len(outputs)+1)
		dest[0] = &count
		for i := range raw {
			dest[i+1] = &raw[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		if count.Valid {
			e.RowCount = &count.Int64
		}
		for i, f := range outputs {
			got, err := programValue(f, raw[i])
			if err != nil {
				return difftest.ErrObservation
			}
			e.Out = append(e.Out, got)
		}
		return nil
	})
}

// Compare only the application message. The driver's formatted error adds
// an error number and the server may append a stack with identifier names.
func programProcedureFailure(err error) *difftest.Failure {
	f := programFailure(err)
	if f == nil {
		return nil
	}
	f.Message = ""
	var e *dm.DmError
	if f.Category == difftest.UserRaised && errors.As(err, &e) {
		f.Message, _, _ = strings.Cut(e.ErrText, "\n")
		f.Message = strings.TrimSuffix(f.Message, "\r")
	}
	return f
}

func (t *programTrial) resetProcedure(ctx context.Context, discard bool) error {
	if discard {
		if err := t.reconnect(ctx); err != nil {
			return err
		}
	}
	if err := t.checkTriggers(ctx, nil); err != nil {
		return err
	}
	if _, err := t.box.conn.ExecContext(ctx, "DELETE FROM "+t.marker()); err != nil {
		return err
	}
	for _, o := range t.contract.Tables {
		if _, err := t.box.conn.ExecContext(ctx, "TRUNCATE TABLE "+t.table(o)); err != nil {
			return err
		}
	}
	return t.Begin(ctx)
}
