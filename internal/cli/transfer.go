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

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/target"
)

// The untagged CLI can capture without linking any target database driver.
var openDestination func(context.Context, config.Target, profile.Report, plan.Plan) (load.Destination, error)

func transfer(args []string, stdout, stderr io.Writer) int {
	apply := args[0] == "apply"
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	configFile := f.String("config", "migration.yaml", "runtime configuration")
	planFile := f.String("plan", "", "plan.json")
	approved := f.String("expected-plan-hash", "", "approved plan digest")
	var yes bool
	var proof, captureFile, captureHash, dir string
	if apply {
		f.StringVar(&captureFile, "capture", "", "sealed capture")
		f.StringVar(&captureHash, "expected-capture-hash", "", "approved capture digest")
		f.StringVar(&proof, "freeze-evidence", "freeze.json", "current freeze evidence")
		f.StringVar(&dir, "run-dir", "", "new run directory")
		f.BoolVar(&yes, "yes", false, "confirm target writes")
	} else {
		f.StringVar(&proof, "freeze-evidence", "", "DBA freeze evidence")
		f.StringVar(&captureFile, "out", "", "new capture file")
	}
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || *planFile == "" || *approved == "" || *configFile == "" || proof == "" || captureFile == "" ||
		apply && (!yes || captureHash == "" || dir == "") {
		fmt.Fprintln(stderr, "expected --plan, --expected-plan-hash and either capture --freeze-evidence --out or apply --capture --expected-capture-hash --run-dir --yes")
		return Usage
	}
	p, err := plan.Read(*planFile, *approved)
	if err != nil {
		fmt.Fprintln(stderr, "plan or DDL approval mismatch")
		return Unsafe
	}
	if !p.Executable || p.Policy.Consistency != "frozen_writes" {
		fmt.Fprintln(stderr, "requires an executable frozen_writes plan")
		return Blocked
	}
	c, err := config.Load(*configFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Usage
	}
	key, err := capture.Key(c.Security.EncryptionKeyEnv)
	if err != nil {
		fmt.Fprintln(stderr, "expected a base64-encoded 32-byte artifact key")
		return Unsafe
	}
	var m capture.Manifest
	if apply {
		m, err = capture.Read(captureFile, p, captureHash, key)
		if err != nil {
			fmt.Fprintln(stderr, "invalid capture, key or approval")
			return Unsafe
		}
		if openDestination == nil {
			fmt.Fprintln(stderr, "apply requires a dm8 build")
			return Blocked
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	fmt.Fprintln(stderr, "checking freeze evidence, source identity and approved metadata")
	src, err := capture.Open(ctx, c, p, proof)
	if err != nil {
		return transferError(stderr, err, Blocked)
	}
	defer src.Close()
	if !apply {
		m, err = src.Capture(ctx)
		if err != nil {
			return transferError(stderr, err, Blocked)
		}
		if err := ctx.Err(); err != nil {
			return transferError(stderr, err, Interrupted)
		}
		h, err := m.Publish(captureFile, p, key)
		if err != nil {
			fmt.Fprintln(stderr, "cannot seal a new capture")
			return Unsafe
		}
		if json.NewEncoder(stdout).Encode(h) != nil {
			return Unsafe
		}
		return OK
	}
	if err := src.CheckEpoch(m.Epoch); err != nil {
		return transferError(stderr, err, Unsafe)
	}
	fmt.Fprintln(stderr, "checking target identity, controller locks and empty namespace")
	dst, err := openDestination(ctx, c.Target, src.Profile, src.Plan)
	if err != nil {
		return transferError(stderr, err, Blocked)
	}
	defer dst.Close()
	run, err := load.Apply(ctx, dir, src, m, dst)
	return loadResult(stdout, stderr, run, err)
}

func loadResult(stdout, stderr io.Writer, run load.Run, err error) int {
	if run.RunID != "" {
		result := struct {
			Result
			RunID         string   `json:"run_id"`
			AttemptID     string   `json:"attempt_id"`
			Completed     int      `json:"completed_chunks"`
			Rows          int64    `json:"loaded_rows"`
			ChunkOutcome  string   `json:"chunk_outcome,omitempty"`
			UnknownChunks []string `json:"unknown_chunks,omitempty"`
		}{Result: Result{Status: run.Status}, RunID: run.RunID, AttemptID: run.AttemptID,
			Completed: run.CompletedChunks, Rows: run.LoadedRows, UnknownChunks: run.UnknownChunks}
		if len(run.UnknownChunks) > 0 {
			result.ChunkOutcome = "UNKNOWN"
		}
		if json.NewEncoder(stdout).Encode(result) != nil && err == nil {
			return Unsafe
		}
	}
	if err != nil {
		return transferError(stderr, err, Recoverable)
	}
	return OK
}

// Never pass driver, filesystem or decoder messages through to the operator.
func transferError(log io.Writer, err error, fallback int) int {
	code, msg := fallback, "unable to complete database operation"
	var preflight *capture.PreflightError
	switch {
	case errors.Is(err, load.ErrUnknown), errors.Is(err, load.ErrGuard):
		code, msg = Unknown, "target outcome or controller ownership requires reconciliation"
	case errors.Is(err, artifact.ErrInvalid), errors.Is(err, target.ErrReceipt), source.IsCertificateError(source.SQLServer, err):
		code, msg = Unsafe, "artifact, identity, receipt, source content or approval mismatch"
	case errors.Is(err, context.Canceled):
		code, msg = Interrupted, "interrupted"
	case errors.As(err, &preflight):
		code, msg = Blocked, preflight.Error()
	case errors.Is(err, multiset.ErrBudget):
		code, msg = Blocked, multiset.ErrBudget.Error()
	case errors.Is(err, load.ErrIndexPrivilege):
		code, msg = Blocked, load.ErrIndexPrivilege.Error()
	case errors.Is(err, load.ErrSequencePrivilege):
		code, msg = Blocked, load.ErrSequencePrivilege.Error()
	case errors.Is(err, target.ErrIncomplete), errors.Is(err, source.ErrWarning):
		code, msg = Blocked, "unhandled warning, incomplete write or stored value mismatch"
	case errors.Is(err, capture.ErrGenerators):
		code, msg = Blocked, capture.ErrGenerators.Error()
	case errors.Is(err, capture.ErrFreeze), errors.Is(err, capture.ErrLimit), errors.Is(err, capture.ErrValue), errors.Is(err, load.ErrConflict):
		code = Blocked
		for _, reason := range []error{capture.ErrFreeze, capture.ErrLimit, capture.ErrValue, load.ErrConflict} {
			if errors.Is(err, reason) {
				msg = reason.Error()
				break
			}
		}
	}
	fmt.Fprintln(log, msg)
	return code
}
