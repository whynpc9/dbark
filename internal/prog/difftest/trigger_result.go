package difftest

import (
	"database/sql"
	"errors"
)

// DMLInputs binds a statement independently of the routine parameters.
// Every conversion is round-tripped before the statement is allowed to
// run. A conversion failure cannot count as an expected trigger error.
type DMLInputs struct {
	Fields []Field
	Values []any
}

func (b *DMLInputs) Add(f Field, v any) {
	b.Fields = append(b.Fields, f)
	b.Values = append(b.Values, v)
}

func (b *DMLInputs) Check(rows *sql.Rows, scan func(*sql.Rows, []Field) ([]any, error)) (err error) {
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(ErrDML, err, closeErr)
		}
	}()
	if len(b.Fields) != len(b.Values) || !rows.Next() {
		return errors.Join(ErrDML, rows.Err())
	}
	actual, err := scan(rows, b.Fields)
	if err != nil || len(actual) != len(b.Fields) {
		return errors.Join(ErrDML, err)
	}
	for i, f := range b.Fields {
		if !f.same(b.Values[i], actual[i]) {
			return ErrDML
		}
	}
	if rows.Next() || rows.NextResultSet() || rows.Err() != nil {
		return errors.Join(ErrDML, rows.Err())
	}
	return nil
}

// ReadAffected rejects any additional result set, even one holding just a
// row count. Only the caller's marker immediately after this DML is valid.
func ReadAffected(rows *sql.Rows, trailer string) (n int64, err error) {
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(ErrDML, err, closeErr)
		}
	}()
	n, err = ReadAffectedRow(rows, trailer)
	if err != nil || rows.NextResultSet() || rows.Err() != nil {
		return 0, errors.Join(ErrDML, err, rows.Err())
	}
	return n, nil
}

// ReadAffectedRow checks exactly one count in this result set. Adapters
// must also consume the entire stream, rejecting additional result sets.
func ReadAffectedRow(rows *sql.Rows, trailer string) (n int64, err error) {
	columns, err := rows.Columns()
	if err != nil || len(columns) != 1 || columns[0] != trailer || !rows.Next() {
		return 0, errors.Join(ErrDML, err, rows.Err())
	}
	if err := rows.Scan(&n); err != nil || n < 0 || rows.Next() || rows.Err() != nil {
		return 0, errors.Join(ErrDML, err, rows.Err())
	}
	return n, nil
}
