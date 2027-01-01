package source

import (
	"context"
	"database/sql"
	"errors"

	"github.com/golang-sql/sqlexp"
	mssql "github.com/microsoft/go-mssqldb"
)

// ViewRows uses the SQL Server message queue because a logger receives
// localized text without error numbers. A nullable aggregate may legitimately
// eliminate NULLs (8153). No other INFO token, SQL error or second result set
// is acceptable, including messages received after the final row.
func ViewRows(ctx context.Context, c *sql.Conn, query string) (Rows, error) {
	r := &viewRows{ctx: ctx}
	rows, err := c.QueryContext(ctx, query, &r.messages)
	if err != nil {
		return nil, err
	}
	// In message mode go-mssqldb returns Rowsq before reading the first
	// response. BeginRead transport errors reach the token stream only,
	// so waiting on Message first would hang on a lost first packet.
	// Rowsq.NextResultSet consumes the initial metadata, not the first row.
	if !rows.NextResultSet() {
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
		return nil, ErrWarning
	}
	r.Rows = rows
	return r, nil
}

type viewRows struct {
	*sql.Rows
	ctx           context.Context
	messages      sqlexp.ReturnMessage
	started, done bool
	err           error
}

func (r *viewRows) Err() error { return errors.Join(r.err, r.Rows.Err()) }

func (r *viewRows) Next() bool {
	if r.done {
		return false
	}
	if r.started {
		if r.Rows.Next() {
			return true
		}
		if r.Rows.Err() != nil {
			r.done = true
			return false
		}
	}
	for !r.done {
		msg := r.messages.Message(r.ctx)
		if r.ctx.Err() != nil {
			r.err = r.ctx.Err()
			break
		}
		switch m := msg.(type) {
		case sqlexp.MsgNext:
			if r.started {
				r.err = ErrWarning
				r.done = true
				break
			}
			r.started = true
			if r.Rows.Next() {
				return true
			}
		case sqlexp.MsgNotice:
			if info, ok := m.Message.(mssql.Error); !ok || info.Number != 8153 {
				r.err = ErrWarning
				r.done = true
			}
		case sqlexp.MsgError:
			r.err = m.Error
			r.done = true
		case sqlexp.MsgRowsAffected:
		case sqlexp.MsgNextResultSet:
			if !r.Rows.NextResultSet() {
				r.done = true
				if !r.started && r.Rows.Err() == nil {
					r.err = ErrWarning
				}
			} else if r.started {
				r.err = ErrWarning
				r.done = true
			}
		default:
			r.err = ErrWarning
			r.done = true
		}
		if r.Rows.Err() != nil {
			break
		}
	}
	r.done = true
	return false
}
