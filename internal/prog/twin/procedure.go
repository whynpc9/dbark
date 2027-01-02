package twin

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/sqlcall"
	"github.com/whynpc9/dbark/internal/source"
)

// procedure starts from an empty, checked twin. The rows are a committed
// baseline, so a ROLLBACK in the procedure cannot erase the fixture itself.
func (s *Session) procedure(ctx context.Context, c difftest.Call) (out difftest.Outcome, err error) {
	if !s.effectsReady || len(c.Rows) != len(s.tables) {
		return out, ErrProcedure
	}
	if s.contract.Trigger != nil {
		if err := s.triggerBindings(ctx); err != nil {
			return out, err
		}
	}
	for _, t := range s.tables {
		if n, err := s.count(ctx, t.name); err != nil || n != 0 {
			return out, errors.Join(err, ErrDirty)
		}
	}
	marker := catalog.QuoteSQLServer("#" + difftest.Trailer())
	if _, err := s.conn.ExecContext(ctx, "CREATE TABLE "+marker+" (n int NOT NULL); BEGIN TRANSACTION"); err != nil {
		return out, err
	}
	discard := false
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), difftest.CallTimeout)
		defer cancel()
		err = errors.Join(err, s.resetProcedure(clean, marker, discard))
	}()
	setup := func(err error) error {
		if out.Setup = sqlcall.Failure(err); out.Setup != nil {
			return nil
		}
		return err
	}
	for i, t := range s.tables {
		if s.seedWithoutTriggers(t.StableID) && len(c.Rows[i]) > 0 {
			if err := s.bulkSeed(ctx, t, c.Rows[i]); err != nil {
				discard = true
				return out, setup(err)
			}
			continue
		}
		if err := s.fill(ctx, t, c.Rows[i]); err != nil {
			return out, setup(err)
		}
	}
	e := &difftest.Effects{Isolation: difftest.Reset}
	if e.Before, err = s.snapshot(ctx, &out); err != nil {
		return out, setup(err)
	}
	if _, err := s.conn.ExecContext(ctx, "COMMIT TRANSACTION; BEGIN TRANSACTION; INSERT INTO "+marker+" VALUES(1)"); err != nil {
		return out, err
	}
	call, cancel := context.WithTimeout(ctx, difftest.CallTimeout)
	defer cancel()
	r := difftest.Result{Procedure: e}
	if tr := s.contract.Trigger; tr != nil {
		out.Arguments = []any{}
		err = difftest.ExecuteDML(c.DML, e, func(d difftest.DML) (int64, error) { return s.triggerDML(call, tr, d) })
	} else {
		out.Arguments, err = s.invoke(call, c, e)
	}
	var abort *triggerAbort
	switch {
	case ctx.Err() == nil && call.Err() != nil:
		discard = true
		out.Results = []difftest.Result{{Timeout: true}}
		return out, nil
	case err == nil:
	case out.Arguments == nil:
		return out, setup(err)
	case errors.Is(err, difftest.ErrObservation), errors.Is(err, difftest.ErrDML), errors.Is(err, source.ErrWarning):
		r.Invalid = true
	case s.contract.Trigger != nil && errors.As(err, &abort):
		// The exact INFO/error pair still needs the rollback witness.
	default:
		if r.Failure = procedureFailure(err); r.Failure == nil {
			return out, err
		}
		e.RowCount, e.Out = nil, nil
	}
	if err := s.transaction(ctx, marker, e); err != nil {
		return out, err
	}
	if abort != nil {
		r.Failure = abort.failure(e, len(s.tables))
		r.Invalid = r.Failure == nil
	}
	out.Results = []difftest.Result{r}
	return out, nil
}

func (s *Session) snapshot(ctx context.Context, keep *difftest.Outcome) ([]difftest.Digest, error) {
	var result []difftest.Digest
	for _, t := range s.tables {
		n, err := s.count(ctx, t.name)
		if err != nil {
			return nil, err
		}
		rows, err := s.tableRows(ctx, t)
		if err != nil {
			return nil, err
		}
		d, saved, err := difftest.ReadTable(t.Table, n, rows, sqlcall.Scan, keep != nil)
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

func (s *Session) invoke(ctx context.Context, c difftest.Call, e *difftest.Effects) (arguments []any, err error) {
	v, err := sqlcall.Prepare(s.contract, c)
	if err != nil {
		return nil, err
	}
	trailer := difftest.Trailer()
	q := v.Batch("int") + "EXEC @r=" + catalog.QuoteSQLServer(s.contract.Schema) + "." + catalog.QuoteSQLServer(s.contract.Name) +
		" " + strings.Join(v.Names, ",") + ";SELECT CONVERT(bigint,@@ROWCOUNT) AS " + catalog.QuoteSQLServer(trailer) + ",CONVERT(bigint,@r)"
	if len(v.Projection) > 0 {
		q += "," + strings.Join(v.Projection, ",")
	}
	ctx, check := source.CheckMessages(ctx)
	rows, err := s.conn.QueryContext(ctx, q, v.Args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close(), check()) }()
	arguments, err = v.Arguments(rows, len(c.Arguments))
	if err != nil {
		return arguments, err
	}
	if !rows.NextResultSet() {
		if rows.Err() != nil {
			return arguments, rows.Err()
		}
		return arguments, difftest.ErrObservation
	}
	return arguments, difftest.ReadProcedure(rows, trailer, e, resultColumn, func(rows *sql.Rows) error {
		n := difftest.Field{Column: catalog.Column{Type: "bigint"}}
		values, err := sqlcall.Scan(rows, append([]difftest.Field{n, n}, v.Outputs...))
		if err != nil {
			return err
		}
		count, ok := values[0].(int64)
		if !ok || values[1] != int64(0) {
			return difftest.ErrObservation
		}
		e.RowCount, e.Out = &count, values[2:]
		return nil
	})
}

// SQL Server can append 266 when a procedure ends the caller's transaction.
// Its actual outcome is measured separately. Other chains are ambiguous.
func procedureFailure(err error) *difftest.Failure {
	var e mssql.Error
	if errors.As(err, &e) && len(e.All) > 1 {
		if len(e.All) == 2 && e.All[1].Number == 266 {
			return sqlcall.Failure(e.All[0])
		}
		return &difftest.Failure{Category: difftest.OtherError}
	}
	return sqlcall.Failure(err)
}

func (s *Session) transaction(ctx context.Context, marker string, e *difftest.Effects) error {
	var depth, state int
	if err := s.conn.QueryRowContext(ctx, "SELECT @@TRANCOUNT,XACT_STATE()").Scan(&depth, &state); err != nil {
		return err
	}
	if depth < 0 || depth > 1 || (depth == 0) != (state == 0) {
		return difftest.ErrObservation
	}
	before, err := s.count(ctx, marker)
	if err != nil {
		return err
	}
	if e.After, err = s.snapshot(ctx, nil); err != nil {
		return err
	}
	if _, err := s.conn.ExecContext(ctx, "IF @@TRANCOUNT>0 ROLLBACK TRANSACTION"); err != nil {
		return err
	}
	after, err := s.count(ctx, marker)
	if err != nil {
		return err
	}
	if e.Transaction, err = difftest.Transaction(before, after); err != nil {
		return err
	}
	if state == -1 {
		if e.Transaction != difftest.Open {
			return difftest.ErrObservation
		}
		e.Transaction = difftest.Doomed
	}
	e.Durable, err = s.snapshot(ctx, nil)
	return err
}

// Only tables proven empty on admission are reset. Re-check identity and the
// inspected definitions before touching them on a replacement connection.
func (s *Session) resetProcedure(ctx context.Context, marker string, discard bool) error {
	if discard {
		if err := s.reconnect(ctx); err != nil {
			return err
		}
		if err := matches(ctx, s.db, s.expected); err != nil {
			return err
		}
	} else if _, err := s.conn.ExecContext(ctx, "IF @@TRANCOUNT>0 ROLLBACK TRANSACTION; DROP TABLE "+marker); err != nil {
		return err
	}
	if err := s.check(ctx); err != nil {
		return err
	}
	for _, t := range s.tables {
		if _, err := s.conn.ExecContext(ctx, "TRUNCATE TABLE "+t.name); err != nil {
			return err
		}
	}
	return nil
}
