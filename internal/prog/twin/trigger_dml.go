package twin

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/sqlcall"
	"github.com/whynpc9/dbark/internal/source"
)

// triggerDML is deliberately a twin session operation. It cannot accept a
// general database handle or use the read-only source connection.
func (s *Session) triggerDML(ctx context.Context, tr *difftest.Trigger, d difftest.DML) (int64, error) {
	quote := catalog.QuoteSQLServer
	var inputs difftest.DMLInputs
	var args []any
	var projections []string
	var invalid bool
	stmt, err := tr.Statement(d, func(o difftest.Table) string {
		return quote(o.Schema) + "." + quote(o.Name)
	}, func(f difftest.Field) string {
		return quote(f.Source)
	}, func(f difftest.Field, v any) string {
		inputs.Add(f, v)
		args = append(args, sqlcall.Bind(f.Column, v))
		mark, err := sqlcall.DMLValue(f.Column, "@p"+strconv.Itoa(len(args)))
		invalid = invalid || err != nil
		projections = append(projections, sqlcall.Project(f.Column, mark))
		return mark
	})
	if err != nil || invalid {
		return 0, difftest.ErrDML
	}
	if len(args) != 0 {
		input, check := source.CheckMessages(ctx)
		rows, err := s.conn.QueryContext(input, "SELECT "+strings.Join(projections, ","), args...)
		if err != nil {
			return 0, errors.Join(difftest.ErrDML, err)
		}
		if err = inputs.Check(rows, sqlcall.Scan); err != nil || check() != nil {
			return 0, errors.Join(difftest.ErrDML, err, check())
		}
	}
	trailer := difftest.Trailer()
	return s.measuredDML(ctx, stmt+"; SELECT CONVERT(bigint,@@ROWCOUNT) AS "+quote(trailer), trailer, args)
}
