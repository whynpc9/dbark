package twin

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/golang-sql/sqlexp"
	mssql "github.com/microsoft/go-mssqldb"

	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/sqlcall"
	"github.com/whynpc9/dbark/internal/source"
)

// An audit-table primary key conflict in a trigger can produce error 2627
// followed by INFO 3621. Defer classification until the independent
// transaction witness and both table snapshots prove a full rollback.
type triggerAbort struct{ cause mssql.Error }

func (*triggerAbort) Error() string { return "trigger statement terminated" }

func (a *triggerAbort) failure(e *difftest.Effects, tables int) *difftest.Failure {
	if e.Transaction != difftest.RolledBack || tables == 0 || len(e.Before) != tables ||
		!slices.Equal(e.Before, e.After) || !slices.Equal(e.Before, e.Durable) {
		return nil
	}
	return sqlcall.Failure(a.cause)
}

// This state belongs to one statement on one twin connection. Never
// decide on localized error text or a warning from an earlier statement.
type triggerMessages struct {
	failure             *mssql.Error
	terminated, trailer bool
}

func (m *triggerMessages) accept(msg sqlexp.RawMessage) error {
	switch v := msg.(type) {
	case sqlexp.MsgError:
		e, ok := v.Error.(mssql.Error)
		if !ok || len(e.All) != 0 || m.failure != nil || m.trailer || e.Class >= 20 {
			return difftest.ErrDML
		}
		m.failure = &e
	case sqlexp.MsgNotice:
		e, ok := v.Message.(mssql.Error)
		if !ok || e.Number != 3621 || e.Class != 0 || e.State != 0 || len(e.All) != 0 || m.terminated ||
			m.failure == nil || m.failure.Number != 2627 || m.failure.Class != 14 || m.failure.State != 1 {
			return source.ErrWarning
		}
		m.terminated = true
	case sqlexp.MsgNext:
		if m.trailer || m.failure != nil {
			return difftest.ErrDML
		}
		m.trailer = true
	case sqlexp.MsgRowsAffected:
		// A nested write's optional DONE count says nothing about the
		// caller's statement. Its private @@ROWCOUNT trailer is mandatory.
	default:
		return difftest.ErrDML
	}
	return nil
}

func (m triggerMessages) finish(warning bool) error {
	if warning != m.terminated {
		return source.ErrWarning
	}
	if m.terminated {
		return &triggerAbort{*m.failure}
	}
	if m.failure != nil {
		return *m.failure
	}
	if !m.trailer {
		return difftest.ErrDML
	}
	return nil
}

func (s *Session) measuredDML(ctx context.Context, stmt, trailer string, args []any) (n int64, err error) {
	ctx, check := source.CheckMessages(ctx)
	var messages sqlexp.ReturnMessage
	rows, err := s.conn.QueryContext(ctx, stmt, append(args, &messages)...)
	if err != nil {
		// Only a complete stream can establish a business failure.
		return 0, errors.Join(difftest.ErrDML, err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(difftest.ErrDML, err, closeErr)
		}
	}()
	return readTriggerDML(ctx, rows, &messages, trailer, check)
}

func readTriggerDML(ctx context.Context, rows *sql.Rows, messages *sqlexp.ReturnMessage, trailer string, check func() error) (int64, error) {
	// In message mode NextResultSet must read the first token. Waiting
	// for a message first could hide a failed initial transport read.
	if !rows.NextResultSet() {
		return 0, errors.Join(difftest.ErrDML, rows.Err())
	}
	var m triggerMessages
	var n int64
	for {
		msg := messages.Message(ctx)
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if _, done := msg.(sqlexp.MsgNextResultSet); done {
			if rows.NextResultSet() {
				continue
			}
			if err := rows.Err(); err != nil {
				return 0, errors.Join(difftest.ErrDML, err)
			}
			return n, m.finish(check() != nil)
		}
		if err := m.accept(msg); err != nil {
			return 0, err
		}
		if _, result := msg.(sqlexp.MsgNext); result {
			value, err := difftest.ReadAffectedRow(rows, trailer)
			if err != nil {
				return 0, err
			}
			n = value
		}
	}
}
