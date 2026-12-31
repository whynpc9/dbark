package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/value"
	"github.com/whynpc9/dbark/internal/verify"
)

var openVerifier func(context.Context, config.Target, profile.Report) (verify.Target, error)

func verifyRun(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("verify", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("run-dir", "", "existing migration run")
	level := f.String("level", "full", "verification level")
	cfg := f.String("config", "migration.yaml", "runtime configuration")
	proof := f.String("freeze-evidence", "freeze.json", "current freeze evidence")
	planFile := f.String("plan", "", "plan.json")
	captureFile := f.String("capture", "", "sealed capture")
	if f.Parse(args) != nil || f.NArg() != 0 || *dir == "" || *level != "full" || *cfg == "" || *proof == "" {
		fmt.Fprintln(stderr, "usage: dbark verify --run-dir DIR --level full [--config FILE] [--plan FILE] [--capture FILE] [--freeze-evidence FILE]")
		return Usage
	}
	if openVerifier == nil {
		fmt.Fprintln(stderr, "verify requires a dm8 build")
		return Blocked
	}
	base := filepath.Dir(filepath.Clean(*dir))
	if *planFile == "" {
		*planFile = filepath.Join(base, "plan", "plan.json")
	}
	if *captureFile == "" {
		*captureFile = filepath.Join(base, "capture.json")
	}
	c, err := config.Load(*cfg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Usage
	}
	run, err := load.Read(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "invalid run identity")
		return Unsafe
	}
	p, err := plan.Read(*planFile, run.PlanHash)
	if err != nil || !p.Executable {
		fmt.Fprintln(stderr, "invalid or blocked plan")
		return Unsafe
	}
	key, err := capture.Key(c.Security.EncryptionKeyEnv)
	if err != nil {
		fmt.Fprintln(stderr, "invalid artifact key")
		return Unsafe
	}
	m, err := capture.Read(*captureFile, p, run.CaptureHash, key)
	if err != nil {
		fmt.Fprintln(stderr, "invalid capture or approval")
		return Unsafe
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	fmt.Fprintln(stderr, "checking source epoch, approved schema and target ownership")
	src, err := capture.Open(ctx, c, p, *proof)
	if err != nil {
		return transferError(stderr, err, Blocked)
	}
	defer src.Close()
	if err := src.CheckEpoch(m.Epoch); err != nil {
		return transferError(stderr, err, Unsafe)
	}
	dst, err := openVerifier(ctx, c.Target, src.Profile)
	if err != nil {
		return transferError(stderr, err, Blocked)
	}
	defer dst.Close()
	fmt.Fprintln(stderr, "verifying complete source and target tables with independent counts")
	report, err := verify.Full(ctx, *dir, run, c, src, m, dst)
	if report.RunID != "" {
		result := struct {
			Result
			RunID    string          `json:"run_id"`
			Level    string          `json:"level"`
			Coverage verify.Coverage `json:"object_coverage"`
		}{Result{Status: report.Status, ReadyForCutover: report.ReadyForCutover}, report.RunID, report.Level, report.Coverage}
		if json.NewEncoder(stdout).Encode(result) != nil && err == nil {
			return Unsafe
		}
	}
	switch {
	case err == nil:
		return OK
	case errors.Is(err, verify.ErrMismatch), errors.Is(err, value.ErrValue), errors.Is(err, capture.ErrValue):
		fmt.Fprintln(stderr, "full verification failed; inspect verify.json")
		return VerifyFailed
	case errors.Is(err, verify.ErrBudget):
		fmt.Fprintln(stderr, "verification memory or temporary disk budget exceeded")
		return Blocked
	default:
		return transferError(stderr, err, Recoverable)
	}
}
