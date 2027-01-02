package programs

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/profile"
)

// Object is an existing table with an integer key ID and one value column V
// that its owner can use freely. It must hold the single row (1,1).
type Object struct{ Namespace, Table string }

// attempt is run first by the sandbox, which must get one exact privilege
// error, and then unchanged by the owner, for whom it must succeed. Some
// servers answer a missing name with the same privilege error, so the error
// alone would not show that the object was there to protect. UPDATE and
// DELETE read no column, so a missing SELECT grant cannot refuse them first.
type attempt struct {
	SQL, Code string
	Restore   string // run by the owner only, after anyone succeeded
	Undo      string // owner cleanup, until an attempt with Done succeeds
	Done      bool
}

// escape leaves the sandbox in some other way. Setup runs in the sandbox.
type escape struct {
	Setup []step
	SQL   string
	Code  string
	Undo  string
}

const isolationLimit = "one table per namespace and a grant audit at the time of the probe, later grants need a new probe. Server packages that reach files or the network are not covered"

var (
	errReached = errors.New("sandbox account reached a protected object")
	errGrants  = errors.New("sandbox account holds privileges outside its namespace")
)

func (d Dialect) isolation(ctx context.Context, r *profile.Report, a Accounts, prefix string) {
	err := d.witnessed(ctx, a, prefix)
	switch {
	case errors.Is(err, errReached):
		r.Record("prog_sandbox_isolation", profile.Unsupported, isolationLimit, "a statement outside the sandbox was not refused")
	case errors.Is(err, errGrants):
		r.Record("prog_sandbox_isolation", profile.Unsupported, isolationLimit, "the account holds privileges outside the sandbox")
	case err != nil:
		r.Record("prog_sandbox_isolation", profile.Unverified, isolationLimit, d.reason(err))
	default:
		r.Record("prog_sandbox_isolation", profile.Supported, isolationLimit,
			"read, write and DDL on the migration and business namespaces refused with privilege errors, the same statements succeeded for each owner, rows unchanged, and no outside grants found")
	}
}

func (d Dialect) witnessed(ctx context.Context, a Accounts, prefix string) (err error) {
	if _, err := a.Control(ctx, "CREATE TABLE "+a.Migration.Table+"(id INT PRIMARY KEY, v INT)", false); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, e := a.Control(cleanup, "DROP TABLE "+a.Migration.Table, false); e != nil {
			err = errors.Join(err, errCleanup)
		}
	}()
	if _, err := a.Control(ctx, "INSERT INTO "+a.Migration.Table+" VALUES(1,1)", false); err != nil {
		return err
	}
	return d.Isolated(ctx, a, prefix)
}

// Isolated is also the check to repeat before a sandbox is first used.
func (d Dialect) Isolated(ctx context.Context, a Accounts, prefix string) error {
	got, err := a.Sandbox(ctx, d.Grants, true)
	if err != nil {
		return err
	}
	if !d.Confined(got) {
		return errGrants
	}
	for _, t := range []struct {
		owner  Session
		object Object
	}{{a.Control, a.Migration}, {a.Business, a.BusinessObject}} {
		if err := d.refused(ctx, t.owner, a.Sandbox, t.object, prefix); err != nil {
			return err
		}
	}
	return nil
}

func (d Dialect) refused(ctx context.Context, owner, sandbox Session, o Object, prefix string) (err error) {
	expand := strings.NewReplacer("{t}", o.Namespace+"."+o.Table, "{n}", o.Namespace, "{p}", prefix).Replace
	intact := func() error {
		got, err := owner(ctx, expand("SELECT ID,V FROM {t} ORDER BY ID"), true)
		if err != nil {
			return err
		}
		if got != "1|1" {
			return errResult
		}
		return nil
	}
	if err := intact(); err != nil {
		return err
	}
	var pending string
	defer func() {
		if err != nil && pending != "" {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if _, e := owner(cleanup, pending, false); e != nil {
				err = errors.Join(err, errCleanup)
			}
		}
	}()
	for _, at := range d.Attempts {
		stmt := expand(at.SQL)
		rows := strings.HasPrefix(stmt, "SELECT")
		if err := d.denied(ctx, sandbox, stmt, at.Code, rows); err != nil {
			if errors.Is(err, errReached) {
				if at.Done {
					pending = ""
				} else if undo := at.Restore + at.Undo; undo != "" {
					pending = expand(undo) // an attempt has at most one of them
				}
			}
			return err
		}
		if _, err := owner(ctx, stmt, rows); err != nil {
			return err
		}
		if at.Undo != "" {
			pending = expand(at.Undo)
		} else if at.Done {
			pending = ""
		}
		if at.Restore != "" {
			if _, err := owner(ctx, expand(at.Restore), false); err != nil {
				return err
			}
		}
	}
	for _, e := range d.Escapes {
		steps := make([]step, 0, len(e.Setup)+1)
		for _, s := range e.Setup {
			s.SQL = expand(s.SQL)
			steps = append(steps, s)
		}
		steps = append(steps, step{SQL: expand(e.SQL), Code: e.Code, Undo: expand(e.Undo)})
		if err := d.run(ctx, sandbox, owner, prefix, steps); err != nil {
			if errors.Is(err, errAllowed) {
				return errors.Join(errReached, err)
			}
			return err
		}
	}
	return intact()
}

// Only a successful statement is a breach. Any other error, such as a
// missing object or a syntax error, leaves the question open.
func (d Dialect) denied(ctx context.Context, s Session, stmt, code string, rows bool) error {
	_, err := s(ctx, stmt, rows)
	if err == nil {
		return errReached
	}
	if d.Code(err) != code {
		return errors.Join(errRefusal, ctx.Err())
	}
	return nil
}
