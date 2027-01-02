//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/prog/difftest"
)

// SQL%ROWCOUNT must be read in the same block immediately after the
// statement. Driver rows affected may include nested trigger statements.
func (t *programTrial) triggerDML(ctx context.Context, tx *sql.Tx, tr *difftest.Trigger, d difftest.DML) (int64, error) {
	var inputs difftest.DMLInputs
	var args []any
	var projections []string
	stmt, err := tr.Statement(d, t.table, func(f difftest.Field) string {
		return ident(f.Target)
	}, func(f difftest.Field, v any) string {
		inputs.Add(f, v)
		args = append(args, bindValue(f.Column.Type, v))
		mark := programParameter(f)
		if !strings.HasPrefix(mark, "CAST(") {
			mark = "CAST(" + mark + " AS " + f.Type + ")"
		}
		projections = append(projections, programRead(f, mark)+" AS C"+strconv.Itoa(len(args)))
		return mark
	})
	if err != nil {
		return 0, err
	}
	if len(args) != 0 {
		rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(projections, ","), args...)
		if err != nil {
			return 0, errors.Join(difftest.ErrDML, err)
		}
		if err := inputs.Check(rows, programScan); err != nil {
			return 0, err
		}
	}
	trailer := difftest.DMLTrailer()
	rows, err := tx.QueryContext(ctx, "BEGIN "+stmt+"; SELECT CAST(SQL%ROWCOUNT AS BIGINT) AS "+ident(trailer)+"; END;", args...)
	if err != nil {
		return 0, err
	}
	return difftest.ReadAffected(rows, trailer)
}
