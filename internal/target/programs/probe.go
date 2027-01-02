package programs

import (
	"context"
	"errors"

	"github.com/whynpc9/dbark/internal/profile"
)

// Accounts are the three pinned sessions of one isolated server. Control is
// the migration account and owns Migration. Business owns an object created
// beforehand by the administrator. Probe creates the migration table itself.
type Accounts struct {
	Control, Sandbox, Business Session
	Migration, BusinessObject  Object
}

// Declare writes every item as unverified before any connection is used.
func Declare(r *profile.Report) {
	r.Profile.Programs = &profile.Programs{}
	for _, k := range profile.ProgramItems {
		r.Record(k, profile.Unverified, "requires sandbox and business test accounts", "not reached")
	}
}

// Unreachable records failed test logins without the driver's message.
func Unreachable(r *profile.Report) {
	for _, k := range []string{"prog_sandbox_workspace", "prog_sandbox_isolation"} {
		r.Record(k, profile.Unverified, "requires sandbox and business test accounts", "sandbox or business login failed or reached another namespace")
	}
}

// Mode records the instance mode. A wrong mode rules out every item, since
// another dialect's results say nothing about the supported one.
func Mode(r *profile.Report, mode, want string) {
	if mode == want {
		r.Record("prog_instance_mode", profile.Supported, "only "+want+" mode is supported for programs", "server reported "+want)
		return
	}
	if mode == "" || mode == "unverified" {
		return
	}
	for _, k := range profile.ProgramItems {
		r.Record(k, profile.Unsupported, "only "+want+" mode is supported for programs", "server reported instance mode "+mode)
	}
}

// Probe runs after the target contract, under the same namespace guard. It
// leaves all three namespaces as it found them or withdraws its claims.
func (d Dialect) Probe(ctx context.Context, r *profile.Report, a Accounts, prefix string) {
	if !r.Tested("prog_instance_mode") {
		return
	}
	fail := func(key, limit string, err error) { r.Record(key, profile.Unverified, limit, d.reason(err)) }
	const workspace = "dedicated empty namespace, disposable fixture"
	if err := d.empty(ctx, a.Sandbox); err != nil {
		r.Record("prog_sandbox_workspace", profile.Unverified, workspace, "sandbox not empty or not inspectable, no changes attempted")
		return
	}
	const list = "names that resolve unqualified in the sandbox session, not a statement about safety or semantics"
	names, forms, packages, err := d.Functions(ctx, a.Control, a.Sandbox)
	if err == nil && (len(names) < 100 || len(forms) == 0) {
		err = errFunctions
	}
	if err != nil {
		fail("prog_function_list", list, err)
	} else {
		r.SetFunctions(names, forms, packages)
		r.Record("prog_function_list", profile.Supported, list, d.Source)
	}
	if err := d.run(ctx, a.Sandbox, a.Control, prefix, d.Workspace); err != nil {
		fail("prog_sandbox_workspace", workspace, err)
	} else {
		r.Record("prog_sandbox_workspace", profile.Supported, workspace,
			"created a table and a routine, wrote and read fixture rows, and removed both")
	}
	a.Migration.Table = prefix + "_w"
	d.isolation(ctx, r, a, prefix)
	for _, it := range d.Items {
		if err := d.run(ctx, a.Sandbox, a.Control, prefix, it.Steps); err != nil {
			fail(it.Name, it.Limit, err)
		} else {
			r.Record(it.Name, it.State, it.Limit, it.Observed)
		}
	}
	cleanup := context.WithoutCancel(ctx)
	if err := errors.Join(ctx.Err(), d.empty(cleanup, a.Sandbox)); err != nil {
		r.Record("prog_sandbox_workspace", profile.Unverified, workspace, "sandbox not confirmed empty after the probe, manual inspection required")
	}
}

func (d Dialect) empty(ctx context.Context, s Session) error {
	got, err := s(ctx, d.Empty, true)
	if err != nil {
		return err
	}
	if got != "0" {
		return errResult
	}
	return nil
}
