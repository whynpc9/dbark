// Package programs measures the procedural features of a target and the
// isolation of the account that will compile untrusted program text. All
// statements are fixed here. Each claim needs an exact result or an exact
// server error, so an unexpected success or failure stays unverified.
package programs

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/profile"
)

var (
	errResult  = errors.New("unexpected program result")
	errRefusal = errors.New("statement failed for another reason")
	errAllowed = errors.New("statement expected to fail succeeded")
	errCleanup = errors.New("program fixture cleanup failed")
)

// Session runs one fixed statement. With rows set it renders every result
// set: columns joined by '|', rows by ';' and sets by '/'.
type Session func(ctx context.Context, stmt string, rows bool) (string, error)

// Warning is a server warning code on a statement that took effect.
type Warning string

func (w Warning) Error() string { return "server warning " + string(w) }

func Conn(c *sql.Conn) Session {
	return func(ctx context.Context, stmt string, want bool) (string, error) {
		if !want {
			_, err := c.ExecContext(ctx, stmt)
			return "", err
		}
		rows, err := c.QueryContext(ctx, stmt)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		var sets []string
		for {
			set, err := render(rows)
			if err != nil {
				return "", err
			}
			sets = append(sets, set)
			if !rows.NextResultSet() {
				break
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return "", err
		}
		return strings.Join(sets, "/"), nil
	}
}

// Guarded repeats an ownership check before every statement.
func Guarded(owns func(context.Context) error, s Session) Session {
	return func(ctx context.Context, stmt string, rows bool) (string, error) {
		if err := owns(ctx); err != nil {
			return "", err
		}
		return s(ctx, stmt, rows)
	}
}

func render(rows *sql.Rows) (string, error) {
	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}
	values := make([]sql.NullString, len(cols))
	dest := make([]any, len(cols))
	for i := range values {
		dest[i] = &values[i]
	}
	var out []string
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return "", err
		}
		fields := make([]string, len(cols))
		for i, v := range values {
			fields[i] = "<null>"
			if v.Valid {
				fields[i] = strings.TrimSpace(v.String)
			}
		}
		out = append(out, strings.Join(fields, "|"))
	}
	return strings.Join(out, ";"), rows.Err()
}

// A step without Want or Code must succeed, without an unexpected warning. Undo removes what the step
// creates. It also runs when a statement expected to fail did succeed.
type step struct {
	SQL  string
	Want string // exact rendered rows
	Code string // exact server error
	Warn string // exact warning of a successful statement
	Undo string
	// Control runs the step in the migration account, for catalogs that the
	// sandbox has no reason to read.
	Control bool
}

// item is recorded with State only if every step matched.
type item struct {
	Name            string
	State           profile.State
	Limit, Observed string
	Steps           []step
}

// Dialect holds one target's measured behavior. "{p}" is a random prefix.
type Dialect struct {
	Kind      string
	Code      func(error) string
	Empty     string // counts the objects in the session's own namespace
	Grants    string // describes the account's own privileges
	Confined  func(string) bool
	Attempts  []attempt
	Escapes   []escape
	Workspace []step
	Items     []item
	// Source describes where the function list came from.
	Source string
	// Functions returns names, forms and packages. The sandbox namespace is
	// still empty, so a resolved name cannot belong to a fixture routine.
	Functions func(ctx context.Context, control, sandbox Session) (names, forms, packages []string, err error)
}

// Functions owns the sentinel for a list that is too small to be real.
var errFunctions = errors.New("incomplete function export")

func (d Dialect) run(ctx context.Context, s, control Session, prefix string, steps []step) (err error) {
	var undo []string
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		for i := len(undo) - 1; i >= 0; i-- {
			if _, e := s(cleanup, undo[i], false); e != nil {
				err = errors.Join(err, errCleanup)
			}
		}
	}()
	for _, st := range steps {
		stmt := strings.ReplaceAll(st.SQL, "{p}", prefix)
		in := s
		if st.Control {
			in = control
		}
		got, e := in(ctx, stmt, st.Want != "")
		var warning Warning
		if errors.As(e, &warning) {
			e = nil
		}
		if e == nil && st.Undo != "" {
			undo = append(undo, strings.ReplaceAll(st.Undo, "{p}", prefix))
		}
		switch {
		case st.Code != "":
			if e == nil {
				return errAllowed
			}
			if d.Code(e) != st.Code {
				return errors.Join(errRefusal, ctx.Err())
			}
		case e != nil:
			return e
		case string(warning) != st.Warn:
			return errResult
		case st.Want != "" && got != strings.ReplaceAll(st.Want, "{p}", prefix):
			return errResult
		}
	}
	return nil
}

// reason never contains driver text, SQL or fixture values.
func (d Dialect) reason(err error) string {
	switch {
	case errors.Is(err, errCleanup):
		return "test objects could not be removed, manual inspection required"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "live check interrupted"
	case errors.Is(err, errAllowed):
		return "a statement expected to be refused succeeded"
	case errors.Is(err, errRefusal):
		return "statement failed with an unexpected error"
	case errors.Is(err, errResult):
		return "observed result differs from the expected one"
	case errors.Is(err, errFunctions):
		return "function export incomplete"
	}
	if c := d.Code(err); c != "" {
		return "server error " + c
	}
	return "live check did not complete"
}
