//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/prog/difftest"
)

var errRemains = errors.New("a sandbox fixture table is not empty")

// programTrial is the target side of a test. It uses the sandbox session, so
// the caller checks the sandbox and its objects before and after the run.
type programTrial struct {
	box      *programBox
	contract *difftest.Contract
}

// Trial makes the sandbox the target side of difftest.
func (b *programBox) Trial(c *difftest.Contract) difftest.Side { return &programTrial{b, c} }

func (t *programTrial) table(o difftest.Table) string {
	return ident(t.box.user) + "." + ident(o.Target)
}

// Begin requires empty fixture tables: nothing may hide in the sandbox. An
// explicit identity value moves the counter and no rollback moves it back, so
// an empty table also gets its counter reset.
func (t *programTrial) Begin(ctx context.Context) error {
	if err := t.checkTriggers(ctx, nil); err != nil {
		return err
	}
	if t.contract.HasEffects() {
		if t.markerName() == "" {
			return difftest.ErrObservation
		}
		var n int64
		if err := t.box.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+t.marker()).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return errRemains
		}
	}
	for _, o := range t.contract.Tables {
		var n int64
		if err := t.box.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+t.table(o)).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return errRemains
		}
		if !slices.ContainsFunc(o.Columns, func(f difftest.Field) bool { return f.Identity }) {
			continue
		}
		if _, err := t.box.conn.ExecContext(ctx, "TRUNCATE TABLE "+t.table(o)); err != nil {
			return err
		}
	}
	return nil
}

func (t *programTrial) End(ctx context.Context) error { return t.Begin(ctx) }

func (t *programTrial) Run(ctx context.Context, c difftest.Call) (out difftest.Outcome, err error) {
	if t.contract.HasEffects() {
		return t.procedure(ctx, c)
	}
	// A switched-on option would outlive the transaction. Each insert turns
	// it off again, and a failed one discards the session.
	tx, err := t.box.conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return out, err
	}
	discard := false
	defer func() {
		e := tx.Rollback()
		if discard {
			err = errors.Join(err, t.reconnect(ctx))
		} else {
			err = errors.Join(err, e)
		}
		if err == nil {
			err = t.Begin(ctx)
		}
	}()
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
	for _, o := range t.contract.Tables {
		rows, err := t.read(ctx, tx, o)
		if err != nil {
			return out, setup(err)
		}
		out.Rows = append(out.Rows, rows)
	}
	v := t.variables(c)
	// An error discards every result set of its block. Echo the arguments in
	// a block of their own.
	if out.Arguments, err = t.echo(ctx, tx, v, len(c.Arguments)); err != nil {
		return out, setup(err)
	}
	r := t.contract.Returns
	call := ident(t.box.user) + "." + ident(t.contract.Target) + v.list()
	for _, body := range []string{
		// A query turns NO_DATA_FOUND into NULL, and a block does not. Both
		// kinds of callers have to see the same result.
		"BEGIN SELECT " + programRead(r, "R") + " FROM (SELECT " + call + " AS R FROM DUAL); END;",
		"R " + r.Type + "; BEGIN R := " + call + "; SELECT " + programRead(r, "R") + "; END;",
	} {
		limited, cancel := context.WithTimeout(ctx, difftest.CallTimeout)
		var raw any
		err := tx.QueryRowContext(limited, v.block(body), v.args...).Scan(&raw)
		expired := ctx.Err() == nil && limited.Err() != nil
		cancel()
		result := difftest.Result{}
		switch {
		case err != nil && expired:
			result.Timeout, discard = true, true
		case err != nil:
			if result.Failure = programFailure(err); result.Failure == nil {
				if result.Failure = t.warning(); result.Failure == nil {
					return out, err
				}
				discard = true
			}
		default:
			if result.Value, err = programValue(r, raw); err != nil {
				result = difftest.Result{Invalid: true}
			}
		}
		out.Results = append(out.Results, result)
		if discard {
			break
		}
	}
	return out, nil
}

// warning is set when the session ended because of a status that the driver
// would have hidden.
func (t *programTrial) warning() *difftest.Failure {
	if n := t.box.refused.Swap(0); n != 0 {
		return &difftest.Failure{Category: difftest.OtherError, Code: "warning " + strconv.Itoa(int(n))}
	}
	return nil
}

// reconnect replaces a session whose state is unknown. Ending it makes the
// server roll back.
func (t *programTrial) reconnect(ctx context.Context) error {
	t.box.conn.Close()
	conn, err := t.box.lease(ctx)
	if err != nil {
		return err
	}
	before := t.box.id
	id, err := identity(ctx, conn, t.box.user)
	if err == nil && !before.Equal(id) {
		err = errSession
	}
	if err != nil {
		conn.Close()
		return err
	}
	t.box.conn, t.box.run = conn, t.box.session(conn)
	return nil
}

func (t *programTrial) fill(ctx context.Context, tx *sql.Tx, o difftest.Table, rows [][]any) error {
	if len(rows) == 0 {
		return nil
	}
	var names, values []string
	var at []int
	identity := false
	for i, f := range o.Columns {
		if f.Computed || f.RowVersion {
			continue
		}
		identity = identity || f.Identity
		at, names, values = append(at, i), append(names, ident(f.Target)), append(values, programParameter(f))
	}
	if identity {
		if _, err := tx.ExecContext(ctx, "SET IDENTITY_INSERT "+t.table(o)+" ON"); err != nil {
			return err
		}
	}
	insert := "INSERT INTO " + t.table(o) + "(" + strings.Join(names, ",") + ") VALUES(" + strings.Join(values, ",") + ")"
	for _, r := range rows {
		args := make([]any, len(at))
		for i, j := range at {
			args[i] = bindValue(o.Columns[j].Column.Type, r[j])
		}
		if _, err := tx.ExecContext(ctx, insert, args...); err != nil {
			return err
		}
	}
	if identity {
		_, err := tx.ExecContext(ctx, "SET IDENTITY_INSERT "+t.table(o)+" OFF")
		return err
	}
	return nil
}

func (t *programTrial) tableRows(ctx context.Context, tx *sql.Tx, o difftest.Table) (*sql.Rows, error) {
	list := make([]string, len(o.Columns))
	for i, f := range o.Columns {
		list[i] = programRead(f, ident(f.Target))
	}
	return tx.QueryContext(ctx, "SELECT "+strings.Join(list, ",")+" FROM "+t.table(o))
}

func (t *programTrial) read(ctx context.Context, tx *sql.Tx, o difftest.Table) ([][]any, error) {
	rows, err := t.tableRows(ctx, tx, o)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]any{}
	for rows.Next() {
		row, err := programScan(rows, o.Columns)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// programScan leaves a value that it cannot decode as an error, which never
// equals a literal.
func programScan(rows *sql.Rows, fields []difftest.Field) ([]any, error) {
	raw, to := make([]any, len(fields)), make([]any, len(fields))
	for i := range raw {
		to[i] = &raw[i]
	}
	if err := rows.Scan(to...); err != nil {
		return nil, err
	}
	for i, f := range fields {
		v, err := programValue(f, raw[i])
		if err != nil {
			v = err
		}
		raw[i] = v
	}
	return raw, nil
}

// variables declares each given argument once with its planned type.
type programVariables struct {
	declare []string
	named   []string
	echo    []string
	fields  []difftest.Field
	at      []int
	args    []any
}

func (t *programTrial) variables(c difftest.Call) programVariables {
	var v programVariables
	for i, f := range t.contract.Parameters {
		if c.Omitted[i] {
			continue
		}
		// The prefix cannot collide: named notation puts the parameter first.
		name := "DBARK_A" + strconv.Itoa(i)
		v.declare = append(v.declare, name+" "+f.Type+" := "+programParameter(f)+";")
		v.named = append(v.named, ident(f.Target)+"=>"+name)
		v.echo = append(v.echo, programRead(f, name)+" AS C"+strconv.Itoa(i))
		v.fields, v.at, v.args = append(v.fields, f), append(v.at, i), append(v.args, bindValue(f.Column.Type, c.Arguments[i]))
	}
	return v
}

func (v programVariables) list() string {
	if len(v.named) == 0 {
		return ""
	}
	return "(" + strings.Join(v.named, ",") + ")"
}

// block puts the declarations in front of a body, which may add its own.
func (v programVariables) block(body string) string {
	if len(v.declare) == 0 && strings.HasPrefix(body, "BEGIN") {
		return body
	}
	return "DECLARE " + strings.Join(v.declare, " ") + " " + body
}

func (t *programTrial) echo(ctx context.Context, tx *sql.Tx, v programVariables, total int) ([]any, error) {
	out := make([]any, total)
	if len(v.echo) == 0 {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, v.block("BEGIN SELECT "+strings.Join(v.echo, ",")+"; END;"), v.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, errors.Join(rows.Err(), sql.ErrNoRows)
	}
	row, err := programScan(rows, v.fields)
	if err != nil {
		return nil, err
	}
	for i, j := range v.at {
		out[j] = row[i]
	}
	return out, rows.Err()
}

const (
	programStamp = "'YYYY-MM-DD HH24:MI:SS.FF7'"
	programZone  = "'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM'"
)

// programParameter converts one bound value to the planned type.
func programParameter(f difftest.Field) string {
	switch f.Column.Type {
	case "char", "varchar", "nchar", "nvarchar", "binary", "varbinary", "uniqueidentifier", "real", "float":
		return "?"
	case "date":
		return "TO_DATE(?,'YYYY-MM-DD')"
	case "datetime", "smalldatetime", "datetime2":
		return "TO_TIMESTAMP(?," + programStamp + ")"
	case "datetimeoffset":
		return "TO_TIMESTAMP_TZ(?," + programZone + ")"
	}
	return "CAST(? AS " + f.Type + ")"
}

// programRead is the projection that programValue understands. Every digit
// that the server holds stays visible.
func programRead(f difftest.Field, x string) string {
	switch f.Column.Type {
	case "tinyint", "smallint", "int", "bigint", "bit":
		return "CAST(" + x + " AS BIGINT)"
	case "decimal", "numeric", "money", "smallmoney":
		return "CAST(" + x + " AS VARCHAR(64))"
	case "date":
		return "TO_CHAR(" + x + ",'YYYY-MM-DD')"
	case "time":
		return "TO_CHAR(" + x + ",'HH24:MI:SS.FF6')"
	case "datetime", "smalldatetime", "datetime2":
		return "TO_CHAR(" + x + "," + programStamp + ")"
	case "datetimeoffset":
		return "TO_CHAR(" + x + "," + programZone + ")"
	}
	return x
}

// programValue reads the projection into the comparison domain and accepts
// one Go type per kind only.
func programValue(f difftest.Field, raw any) (any, error) {
	v, err := readValue(f.Column.Type, raw)
	if err != nil || v == nil {
		return nil, err
	}
	ok := true
	switch f.Column.Type {
	case "tinyint", "smallint", "int", "bigint":
		_, ok = v.(int64)
	case "decimal", "numeric", "money", "smallmoney", "char", "varchar", "nchar", "nvarchar":
		_, ok = v.(string)
	case "real", "float":
		_, ok = v.(float64)
	case "binary", "varbinary", "uniqueidentifier":
		_, ok = v.([]byte)
	}
	if !ok {
		return nil, fmt.Errorf("unexpected %T from the target", v)
	}
	return v, nil
}

// programFailure is nil unless the server itself refused the statement.
func programFailure(err error) *difftest.Failure {
	d := diagnostic(err)
	if d == nil {
		return nil
	}
	return &difftest.Failure{Category: programCategory(d.Code), Code: d.Code, Message: d.Message}
}

// programCategory holds measured codes. Others stay unclassified and are
// then not comparable.
func programCategory(code string) string {
	switch code {
	case "-6103":
		return difftest.DivideZero
	case "-6111", "-6118", "-6133", "-6134", "-6147":
		return difftest.Conversion
	case "-6102", "-6149":
		return difftest.Overflow
	case "-6108":
		return difftest.Truncation
	case "-6860":
		return difftest.Domain
	case "-7046":
		return difftest.Cardinality
	case "-7065":
		return difftest.NoData
	case "-3306", "-6602", "-6604", "-6607", "-6609":
		return difftest.Constraint
	case "-15001":
		return difftest.UserRaised
	}
	if n, err := strconv.Atoi(code); err == nil {
		switch {
		case n >= -20999 && n <= -20001:
			return difftest.UserRaised
		case n >= -5599 && n <= -5500:
			return difftest.Permission
		}
	}
	return difftest.OtherError
}
