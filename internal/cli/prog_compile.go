package cli

import (
	"context"
	"fmt"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// progCompile needs the sandbox account only. The configuration names it, and
// no other secret in that file is read.
func progCompile(c *progCall) int {
	path := c.flags.String("config", "", "migration YAML with a programs section")
	if !c.parse(1, 1) || *path == "" {
		return c.misuse()
	}
	cfg, err := config.LoadSandbox(*path)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	// The sandbox comes first. A compile that waits for it must not keep the
	// prog directory or a workspace from others.
	if err := c.lock(locks.Sandbox, locks.Exclusive); err != nil {
		return c.fail(err, Unsafe)
	}
	s, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer s.Close()
	if code, stop := c.unsupported(s); stop {
		return code
	}
	checked, err := s.lint()
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if checked.Status != "lint_ok" {
		return c.lintResult(s, checked)
	}
	if s.registry == nil {
		return c.fail(sandbox.ErrNotAdmitted, Blocked)
	}
	job, err := c.job(s, cfg.Programs.Sandbox.Namespace)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	ctx, cancel := context.WithTimeout(c.ctx, progTimeout)
	defer cancel()
	target, code := c.openSandbox(ctx, cfg, s.root)
	if code != OK {
		return code
	}
	defer target.Close()
	fmt.Fprintln(c.stderr, "checking sandbox isolation and compiling")
	report, err := s.registry.Compile(ctx, target, job)
	if err != nil {
		// The sandbox may have changed. Let the state follow the registry.
		_ = s.gather()
		return c.fail(err, Blocked)
	}
	if err := s.gather(); err != nil {
		return c.fail(err, Unsafe)
	}
	report.Inputs = s.inputs
	if err := s.space.Record("compile", report.Passed(), s.inputs, report); err != nil {
		return c.fail(err, Unsafe)
	}
	code, text := OK, "compiled"
	if !report.Passed() {
		code, text = VerifyFailed, findingText(report.Findings)
	}
	return c.emit(lintResult{s.state(report.Status), report.Findings, workspace.ResultFile("compile")}, text, code)
}

// job collects what the object needs. A called routine counts only while its
// own workspace is compiled, with the text that the sandbox holds.
func (c *progCall) job(s *subject, namespace string) (sandbox.Job, error) {
	j := sandbox.Job{Context: s.context, File: workspace.TargetFile, SQL: s.target}
	if namespace != s.registry.Identity.Namespace {
		return j, artifact.ErrInvalid
	}
	for _, r := range s.context.Relations {
		for _, e := range s.builder.plan.Objects {
			if e.StableID != r.StableID {
				continue
			}
			if r.Kind == sandbox.View {
				v, err := sandbox.TriggerView(s.builder.plan.Contract, e, namespace)
				if err != nil {
					return j, err
				}
				j.Views = append(j.Views, v)
				continue
			}
			ddl, err := s.builder.plan.SandboxTable(e, namespace)
			if err != nil {
				return j, err
			}
			j.Tables = append(j.Tables, sandbox.TableSpec{StableID: r.StableID, Name: r.Name, DDL: ddl})
		}
	}
	if s.context.Target.Kind == sandbox.Procedure || s.context.Target.Kind == sandbox.Trigger {
		j.Tables = append(j.Tables, s.registry.TransactionTable())
	}
	for _, r := range s.context.Routines {
		if !s.root.Exists(r.StableID) {
			return j, sandbox.ErrDependency
		}
		// Another agent may hold the routine. Look at it without writing.
		need, err := s.builder.peek(s.registry, s.twin, r.StableID)
		if err != nil {
			return j, err
		}
		state, sum := need.space.State, need.inputs[workspace.InTarget]
		err = need.space.Workable()
		need.Close()
		if err != nil {
			return j, err
		}
		if !state.Reached(workspace.Compiled) {
			return j, sandbox.ErrDependency
		}
		j.Routines = append(j.Routines, sandbox.RoutineSpec{StableID: r.StableID, Name: r.Name, SQLSHA256: sum, Context: need.context, SQL: need.target})
	}
	return j, nil
}

// openSandbox requires that the configuration still names the bound profile.
func (c *progCall) openSandbox(ctx context.Context, cfg config.Config, root *workspace.Root) (sandbox.Target, int) {
	open := adapters[cfg.Target.Kind].sandbox
	if open == nil {
		fmt.Fprintln(c.stderr, "this command requires a build with the configured target adapter, such as -tags=dm8")
		return nil, Blocked
	}
	report, code := c.boundProfile(cfg, root)
	if code != OK {
		return nil, code
	}
	t, err := open(ctx, cfg, report)
	if err != nil {
		return nil, c.fail(err, Blocked)
	}
	return t, OK
}

func (c *progCall) boundProfile(cfg config.Config, root *workspace.Root) (profile.Report, int) {
	report, err := root.Profile()
	if err != nil {
		return report, c.fail(err, Unsafe)
	}
	now, err := profile.Read(cfg.Target.ProfileFile)
	if err != nil || now.Profile.ID != report.Profile.ID {
		return report, c.fail(artifact.ErrInvalid, Unsafe)
	}
	if missing := report.ProgramRestrictions(); len(missing) > 0 {
		fmt.Fprintln(c.stderr, "the target profile does not admit program compilation:", missing)
		return report, Blocked
	}
	return report, OK
}
