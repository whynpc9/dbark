package programs

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Admit is the full check before a sandbox is registered. Every statement
// that the sandbox must not run is also run by the owner of the protected
// object, so a refusal proves protection and not a missing object. It leaves
// all three namespaces as it found them.
func (d Dialect) Admit(ctx context.Context, a Accounts, prefix string) error {
	if err := d.empty(ctx, a.Sandbox); err != nil {
		return errors.Join(ErrOccupied, ctx.Err())
	}
	a.Migration.Table = prefix + "_W"
	if err := d.witnessed(ctx, a, prefix); err != nil {
		return err
	}
	return d.empty(ctx, a.Sandbox)
}

// ErrOccupied keeps prog away from an account that is used for anything else.
var ErrOccupied = errors.New("the sandbox namespace is not empty or not readable")

// Breached reports a proven way out of the sandbox, in contrast to a check
// that could not be completed.
func Breached(err error) bool { return errors.Is(err, errReached) || errors.Is(err, errGrants) }

// Repeat is the part of the check that needs the sandbox account alone. It
// runs before every use of a registered sandbox. Each statement must still be
// refused with its exact privilege error. Only
// call it where the server answers a missing object with another code, as DM8
// does. Elsewhere the refusal alone would not show that the witness exists.
func (d Dialect) Repeat(ctx context.Context, sandbox Session, migration string, witness Object, prefix string) error {
	got, err := sandbox(ctx, d.Grants, true)
	if err != nil {
		return err
	}
	if !d.Confined(got) {
		return errGrants
	}
	try := func(stmt, code, undo string) error {
		err := d.denied(ctx, sandbox, stmt, code, strings.HasPrefix(stmt, "SELECT"))
		if errors.Is(err, errReached) && undo != "" {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if _, e := sandbox(cleanup, undo, false); e != nil {
				err = errors.Join(err, errCleanup)
			}
		}
		return err
	}
	for _, o := range []Object{witness, {Namespace: migration}} {
		expand := strings.NewReplacer("{t}", o.Namespace+"."+o.Table, "{n}", o.Namespace, "{p}", prefix).Replace
		for _, at := range d.Attempts {
			if at.Done || o.Table == "" && strings.Contains(at.SQL, "{t}") {
				continue // needs an object that only the owner can provide
			}
			if err := try(expand(at.SQL), at.Code, expand(at.Undo+at.Restore)); err != nil {
				return err
			}
		}
		for _, e := range d.Escapes {
			if len(e.Setup) > 0 || o.Table == "" && strings.Contains(e.SQL, "{t}") {
				continue
			}
			if err := try(expand(e.SQL), e.Code, expand(e.Undo)); err != nil {
				return err
			}
		}
	}
	return nil
}
