// Package sqlcall binds and decodes SQL Server calls. It opens no connection,
// starts no transaction and performs no fixture changes.
package sqlcall

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
)

// Settings fixes everything that a caller's session could change. Options
// stored with the function keep precedence.
const Settings = `SET XACT_ABORT ON; SET NOCOUNT ON; SET ANSI_NULLS ON; SET ANSI_PADDING ON; SET ANSI_WARNINGS ON; SET ARITHABORT ON;
SET CONCAT_NULL_YIELDS_NULL ON; SET QUOTED_IDENTIFIER ON; SET NUMERIC_ROUNDABORT OFF; SET LANGUAGE us_english; SET DATEFORMAT mdy; SET DATEFIRST 7;
SET LOCK_TIMEOUT 4000; SET TRANSACTION ISOLATION LEVEL READ COMMITTED`

// Scan keeps a value that cannot be decoded as a marker, which never equals
// a literal.
func Scan(rows *sql.Rows, fields []difftest.Field) ([]any, error) {
	raw, to := make([]any, len(fields)), make([]any, len(fields))
	for i := range raw {
		to[i] = &raw[i]
	}
	if err := rows.Scan(to...); err != nil {
		return nil, err
	}
	for i, f := range fields {
		v, err := decode(f.Column, raw[i])
		if err != nil {
			v = errValue
		}
		raw[i] = v
	}
	return raw, nil
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Scalar returns the arguments as the variables hold them, even if the function
// then fails. arguments is nil if they could not be assigned.
func Scalar(ctx context.Context, q queryer, contract *difftest.Contract, c difftest.Call) ([]any, difftest.Result, error) {
	return oneValue(ctx, q, contract, c, false)
}

// Singleton is for a verified one-column inline TVF only. Reject zero or
// multiple rows instead of discarding results the engine cannot compare.
func Singleton(ctx context.Context, tx *sql.Tx, contract *difftest.Contract, c difftest.Call) ([]any, difftest.Result, error) {
	return oneValue(ctx, tx, contract, c, true)
}

func oneValue(ctx context.Context, q queryer, contract *difftest.Contract, c difftest.Call, inline bool) (arguments []any, r difftest.Result, err error) {
	var sets, echo, names []string
	var args []any
	var given []difftest.Field
	var at []int
	for i, f := range contract.Parameters {
		if c.Omitted[i] {
			names = append(names, "DEFAULT")
			continue
		}
		typ, err := declare(f.Column)
		if err != nil {
			return nil, r, err
		}
		args = append(args, Bind(f.Column, c.Arguments[i]))
		v := fmt.Sprintf("@x%d", i)
		sets = append(sets, v+" "+typ+"="+Assign(f.Column, "@p"+strconv.Itoa(len(args))))
		names, echo = append(names, v), append(echo, Project(f.Column, v))
		given, at = append(given, f), append(at, i)
	}
	typ, err := declare(contract.Returns.Column)
	if err != nil {
		return nil, r, err
	}
	batch := "DECLARE " + strings.Join(append(sets, "@r "+typ), ",") + ";"
	if len(echo) == 0 {
		echo = []string{"1"}
	}
	batch += "SELECT " + strings.Join(echo, ",") + ";"
	call := catalog.QuoteSQLServer(contract.Schema) + "." + catalog.QuoteSQLServer(contract.Name) + "(" + strings.Join(names, ",") + ")"
	if inline {
		batch += "SELECT TOP (2) " + Project(contract.Returns.Column, catalog.QuoteSQLServer(contract.Returns.Column.Name)) + " FROM " + call
	} else {
		batch += "SET @r=" + call + ";SELECT " + Project(contract.Returns.Column, "@r")
	}
	rows, err := q.QueryContext(ctx, batch, args...)
	if err != nil {
		return nil, r, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, r, errors.Join(rows.Err(), errNoRow(rows.Err()))
	}
	arguments = make([]any, len(c.Arguments))
	if len(given) > 0 {
		row, err := Scan(rows, given)
		if err != nil {
			return nil, r, err
		}
		for i, j := range at {
			arguments[j] = row[i]
		}
	}
	if rows.Next() {
		return nil, r, errValue
	}
	if !rows.NextResultSet() || !rows.Next() {
		return arguments, r, errors.Join(rows.Err(), errNoRow(rows.Err()))
	}
	row, err := Scan(rows, []difftest.Field{contract.Returns})
	if err != nil {
		return arguments, r, err
	}
	if r.Value = row[0]; r.Value == any(errValue) {
		r.Value, r.Invalid = nil, true
	}
	if rows.Next() {
		return arguments, difftest.Result{}, errValue
	}
	return arguments, r, rows.Err()
}

func errNoRow(err error) error {
	if err == nil {
		return sql.ErrNoRows
	}
	return nil
}

// Failure is nil unless the server itself refused a statement.
func Failure(err error) *difftest.Failure {
	var e interface {
		error
		SQLErrorNumber() int32
		SQLErrorMessage() string
		SQLErrorClass() uint8
	}
	if !errors.As(err, &e) || e.SQLErrorClass() >= 20 { // 20 and up end the connection
		return nil
	}
	return &difftest.Failure{Category: category(e.SQLErrorNumber()), Code: strconv.Itoa(int(e.SQLErrorNumber())), Message: e.SQLErrorMessage()}
}

// category maps the numbers that were measured or are documented. Everything
// else stays unclassified and is then not comparable.
func category(n int32) string {
	switch n {
	case 8134:
		return difftest.DivideZero
	case 241, 242, 245, 235, 289, 295, 296, 8114, 8169:
		return difftest.Conversion
	case 220, 232, 248, 517, 535, 8115, 8727:
		return difftest.Overflow
	case 2628, 8152:
		return difftest.Truncation
	case 536, 537, 3623, 1014:
		return difftest.Domain
	case 512:
		return difftest.Cardinality
	case 515, 547, 2601, 2627:
		return difftest.Constraint
	case 229, 230, 297, 300, 262:
		return difftest.Permission
	}
	if n >= 50000 {
		return difftest.UserRaised
	}
	return difftest.OtherError
}
