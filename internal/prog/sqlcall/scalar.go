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
		v, err := Decode(f.Column, raw[i])
		if err != nil {
			v = errValue
		}
		raw[i] = v
	}
	return raw, nil
}

// Variables bind one typed parameter list and echo the inputs before the call.
// Only the twin runner may execute a procedure.
type Variables struct {
	sets, echo, Names, Projection []string
	Args                          []any
	given, Outputs                []difftest.Field
	at                            []int
}

func Prepare(contract *difftest.Contract, c difftest.Call) (vrs Variables, err error) {
	if len(c.Arguments) != len(contract.Parameters) || len(c.Omitted) != len(c.Arguments) {
		return vrs, errValue
	}
	for i, f := range contract.Parameters {
		if c.Omitted[i] {
			vrs.Names = append(vrs.Names, "DEFAULT")
			continue
		}
		typ, err := declare(f.Column)
		if err != nil {
			return vrs, err
		}
		vrs.Args = append(vrs.Args, Bind(f.Column, c.Arguments[i]))
		v := fmt.Sprintf("@x%d", i)
		vrs.sets = append(vrs.sets, v+" "+typ+"="+Assign(f.Column, "@p"+strconv.Itoa(len(vrs.Args))))
		vrs.echo = append(vrs.echo, Project(f.Column, v))
		if f.Output {
			vrs.Outputs = append(vrs.Outputs, f)
			vrs.Projection = append(vrs.Projection, Project(f.Column, v))
			v += " OUTPUT"
		}
		vrs.Names = append(vrs.Names, v)
		vrs.given, vrs.at = append(vrs.given, f), append(vrs.at, i)
	}
	if len(vrs.echo) == 0 {
		vrs.echo = []string{"1"}
	}
	return vrs, nil
}

func (v Variables) Batch(result string) string {
	return "DECLARE " + strings.Join(append(v.sets, "@r "+result), ",") + ";SELECT " + strings.Join(v.echo, ",") + ";"
}

func (v Variables) Arguments(rows *sql.Rows, n int) ([]any, error) {
	if !rows.Next() {
		return nil, errors.Join(rows.Err(), errNoRow(rows.Err()))
	}
	arguments := make([]any, n)
	if len(v.given) > 0 {
		row, err := Scan(rows, v.given)
		if err != nil {
			return nil, err
		}
		for i, j := range v.at {
			arguments[j] = row[i]
		}
	}
	if rows.Next() {
		return nil, errValue
	}
	return arguments, rows.Err()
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
	if contract.Procedure != nil {
		return nil, r, errValue
	}
	v, err := Prepare(contract, c)
	if err != nil {
		return nil, r, err
	}
	typ, err := declare(contract.Returns.Column)
	if err != nil {
		return nil, r, err
	}
	batch := v.Batch(typ)
	call := catalog.QuoteSQLServer(contract.Schema) + "." + catalog.QuoteSQLServer(contract.Name) + "(" + strings.Join(v.Names, ",") + ")"
	if inline {
		batch += "SELECT TOP (2) " + Project(contract.Returns.Column, catalog.QuoteSQLServer(contract.Returns.Column.Name)) + " FROM " + call
	} else {
		batch += "SET @r=" + call + ";SELECT " + Project(contract.Returns.Column, "@r")
	}
	rows, err := q.QueryContext(ctx, batch, v.Args...)
	if err != nil {
		return nil, r, err
	}
	defer rows.Close()
	arguments, err = v.Arguments(rows, len(c.Arguments))
	if err != nil {
		// A call failure can arrive when the driver finishes the echo set.
		return arguments, r, err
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
