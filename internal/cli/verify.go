package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/value"
	"github.com/whynpc9/dbark/internal/verify"
)

func verifyRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("verify", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var paths runFiles
	paths.flags(f, true)
	var level string
	f.Func("level", "assert the approved verification level", func(s string) error {
		if level != "" || (s != "full" && s != "sampled") {
			return errors.New("invalid verification level")
		}
		level = s
		return nil
	})
	values := f.Bool("diagnostic-values", false, "include differing canonical values in encrypted verify-details.enc")
	if f.Parse(args) != nil || f.NArg() != 0 || paths.dir == "" || paths.config == "" || !paths.valid(f) {
		fmt.Fprintln(stderr, "usage: dbark verify --run-dir DIR [--level full|sampled] [--diagnostic-values] [--config FILE] [--package DIR | --plan FILE --capture FILE --freeze-evidence FILE]")
		return Usage
	}
	if len(adapters) == 0 {
		fmt.Fprintln(stderr, "requires a dm8, kingbasees or oceanbase build")
		return Blocked
	}
	c, err := paths.loadConfig(false)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Usage
	}
	openVerifier := adapters[c.Target.Kind].verifier
	if openVerifier == nil {
		fmt.Fprintln(stderr, "verify requires a build with the configured target adapter")
		return Blocked
	}
	if level != "" && level != c.Verification.Level {
		fmt.Fprintln(stderr, "verification level must match the approved configuration")
		return Usage
	}
	defer measureResources(c.Limits, stderr)()
	run, err := load.Read(paths.dir)
	if err != nil {
		fmt.Fprintln(stderr, "invalid run identity")
		return Unsafe
	}
	// The mutable cache alone cannot authorize writing a continuity
	// failure into a run, even before target verification begins.
	binding, err := load.ReadBinding(paths.dir)
	if err != nil || binding.Identity != run.Identity {
		fmt.Fprintln(stderr, "invalid verification binding")
		return Unsafe
	}
	src, m, code := paths.inputs(ctx, stderr, c, binding.Identity)
	if code != OK {
		return code
	}
	defer src.Close()
	dst, err := openVerifier(ctx, c.Target, src.Profile)
	if err != nil {
		return transferError(stderr, err, Blocked)
	}
	defer dst.Close()
	fmt.Fprintln(stderr, "verifying with independent counts and", src.Plan.Verification.Level, "content comparison")
	report, err := verify.Execute(ctx, paths.dir, run, c, src, m, dst, verify.Options{DiagnosticValues: *values})
	if report.RunID != "" {
		result := struct {
			Result
			RunID          string          `json:"run_id"`
			Level          string          `json:"level"`
			Conclusion     string          `json:"conclusion"`
			ApprovedLosses int             `json:"approved_loss_count"`
			ScopeComplete  bool            `json:"scope_complete"`
			Excluded       int             `json:"excluded_object_count"`
			Coverage       verify.Coverage `json:"object_coverage"`
		}{Result: Result{Status: report.Status, ReadyForCutover: report.ReadyForCutover},
			RunID: report.RunID, Level: report.Level, Conclusion: report.Conclusion,
			ApprovedLosses: len(report.LossReport), Coverage: report.Coverage, ScopeComplete: report.ScopeComplete, Excluded: len(report.Excluded)}
		if json.NewEncoder(stdout).Encode(result) != nil && err == nil {
			return Unsafe
		}
	}
	switch {
	case err == nil:
		return OK
	case errors.Is(err, deploy.ErrIncomplete):
		fmt.Fprintln(stderr, deploy.ErrIncomplete)
		return Blocked
	case errors.Is(err, deploy.ErrNotReady):
		fmt.Fprintln(stderr, deploy.ErrNotReady)
		return Blocked
	case errors.Is(err, deploy.ErrConflict):
		fmt.Fprintln(stderr, deploy.ErrConflict)
		return Unsafe
	case errors.Is(err, verify.ErrMismatch), errors.Is(err, value.ErrValue), errors.Is(err, capture.ErrValue):
		fmt.Fprintln(stderr, "verification failed; inspect verify.json")
		return VerifyFailed
	case errors.Is(err, verify.ErrBudget):
		fmt.Fprintln(stderr, "verification memory or temporary disk budget exceeded")
		return Blocked
	default:
		return transferError(stderr, err, Recoverable)
	}
}
