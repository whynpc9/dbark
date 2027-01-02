package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/failure"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/spool"
	"github.com/whynpc9/dbark/internal/target"
)

func transfer(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	apply := args[0] == "apply"
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	configFile := f.String("config", "migration.yaml", "runtime configuration")
	planFile := f.String("plan", "", "plan.json")
	approved := f.String("expected-plan-hash", "", "approved plan digest")
	var yes bool
	var proof, captureFile, captureHash, dir, archive string
	if apply {
		f.StringVar(&archive, "package", "", "sealed offline package")
		f.StringVar(&captureFile, "capture", "", "sealed capture")
		f.StringVar(&captureHash, "expected-capture-hash", "", "approved capture digest")
		f.StringVar(&proof, "freeze-evidence", "freeze.json", "current freeze evidence")
		f.StringVar(&dir, "run-dir", "", "new run directory")
		f.BoolVar(&yes, "yes", false, "confirm target writes")
	} else {
		f.StringVar(&proof, "freeze-evidence", "", "DBA freeze evidence")
		f.StringVar(&archive, "package-out", "", "new or interrupted migration package")
		f.StringVar(&captureFile, "out", "", "new capture file")
	}
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || *approved == "" || *configFile == "" ||
		apply && (!yes || captureHash == "" || dir == "") ||
		apply && !validSourceFlags(f, archive, *planFile, captureFile, proof) ||
		(!apply || archive == "") && (*planFile == "" || proof == "" || captureFile == "" && archive == "") {
		fmt.Fprintln(stderr, "expected capture --plan --expected-plan-hash --freeze-evidence with --out or --package-out, or apply --expected-plan-hash --expected-capture-hash --run-dir --yes with --package or --plan and --capture")
		return Usage
	}
	recovering := !apply && archive != "" && capture.HasSeal(archive)
	if apply && archive != "" {
		if !capture.SeparatePaths(archive, dir) {
			fmt.Fprintln(stderr, "run directory must be outside the package")
			return Usage
		}
		if len(adapters) == 0 {
			fmt.Fprintln(stderr, "requires a dm8, kingbasees or oceanbase build")
			return Blocked
		}
		c, err := config.LoadOffline(*configFile)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return Usage
		}
		if adapters[c.Target.Kind].destination == nil {
			fmt.Fprintln(stderr, "apply requires the configured target adapter")
			return Blocked
		}
		defer measureResources(c.Limits, stderr)()
		fmt.Fprintln(stderr, "verifying sealed package, source proof and approved contract")
		src, m, err := capture.OpenPackage(ctx, c, archive, *approved, captureHash)
		if err != nil {
			return transferError(stderr, err, Unsafe)
		}
		defer src.Close()
		return applyCapture(ctx, stdout, stderr, c, src, m, dir)
	}
	p, err := plan.Read(*planFile, *approved)
	if err != nil {
		fmt.Fprintln(stderr, "plan or DDL approval mismatch")
		return Unsafe
	}
	if !p.Executable || !capture.SupportedEvidence(p.Policy.Consistency) {
		fmt.Fprintln(stderr, "requires an executable plan with frozen_writes or immutable_source evidence")
		return Blocked
	}
	loadConfig := config.Load
	if recovering {
		loadConfig = config.LoadOffline
	}
	c, err := loadConfig(*configFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Usage
	}
	defer measureResources(c.Limits, stderr)()
	existing := false
	if !apply && captureFile != "" {
		_, err := os.Lstat(captureFile)
		existing = !errors.Is(err, os.ErrNotExist)
		if archive != "" && !capture.SeparatePaths(archive, captureFile) {
			fmt.Fprintln(stderr, "capture output must be outside the package")
			return Unsafe
		}
		if existing && !recovering && (archive != "" || !capture.HasSealedSpool(c, p, captureFile)) {
			fmt.Fprintln(stderr, "capture output must be new or match an existing sealed export")
			return Unsafe
		}
	}
	key, err := capture.Key(c.Security.EncryptionKeyEnv)
	if err != nil {
		fmt.Fprintln(stderr, "expected a base64-encoded 32-byte artifact key")
		return Unsafe
	}
	if !recovering {
		fmt.Fprintln(stderr, "checking freeze evidence, source identity and approved metadata")
	}
	if apply {
		m, err := capture.Read(captureFile, p, captureHash, key)
		if err != nil || m.Offline() {
			fmt.Fprintln(stderr, "invalid standalone capture, key or approval")
			return Unsafe
		}
		if adapters[c.Target.Kind].destination == nil {
			fmt.Fprintln(stderr, "apply requires the configured target adapter")
			return Blocked
		}
		src, err := capture.Open(ctx, c, p, proof)
		if err != nil {
			return transferError(stderr, err, Blocked)
		}
		defer src.Close()
		if err := src.CheckEpoch(m.Epoch); err != nil {
			return transferError(stderr, err, Unsafe)
		}
		if err := src.AttachSpools(ctx, c, m); err != nil {
			return transferError(stderr, err, Unsafe)
		}
		return applyCapture(ctx, stdout, stderr, c, src, m, dir)
	}
	var m capture.Manifest
	if recovering {
		fmt.Fprintln(stderr, "verifying sealed package to recover the original capture approval")
		m, err = capture.RecoverPackage(ctx, c, p, archive, proof)
		if err != nil {
			return transferError(stderr, err, Unsafe)
		}
	} else {
		m, err = capture.Export(ctx, c, p, proof, archive, captureFile)
		if err != nil {
			return transferError(stderr, err, Blocked)
		}
	}
	if err := ctx.Err(); err != nil {
		return transferError(stderr, err, Interrupted)
	}
	var h capture.Header
	if captureFile != "" && !existing {
		h, err = m.Publish(captureFile, p, key)
	} else {
		h, err = m.Header(p)
		if err == nil && existing {
			_, err = capture.Read(captureFile, p, h.CaptureHash, key)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "cannot publish or authenticate the capture output")
		return Unsafe
	}
	if json.NewEncoder(stdout).Encode(h) != nil {
		return Unsafe
	}
	return OK
}

func applyCapture(ctx context.Context, stdout, stderr io.Writer, c config.Config, src *capture.Reader, m capture.Manifest, dir string) int {
	fmt.Fprintln(stderr, "checking target identity, controller locks and empty namespace")
	dst, err := adapters[c.Target.Kind].destination(ctx, c.Target, src.Profile, src.Plan)
	if err != nil {
		return transferError(stderr, err, Blocked)
	}
	defer dst.Close()
	run, err := load.Apply(ctx, dir, src, m, dst)
	return loadResult(stdout, stderr, run, err)
}

func loadResult(stdout, stderr io.Writer, run load.Run, err error) int {
	if err != nil && len(run.UnknownChunks) > 0 {
		err = errors.Join(load.ErrUnknown, err)
	}
	if run.RunID != "" {
		result := struct {
			Result
			RunID         string        `json:"run_id"`
			AttemptID     string        `json:"attempt_id"`
			Completed     int           `json:"completed_chunks"`
			Rows          int64         `json:"loaded_rows"`
			ChunkOutcome  string        `json:"chunk_outcome,omitempty"`
			UnknownChunks []string      `json:"unknown_chunks,omitempty"`
			ErrorClass    failure.Class `json:"error_class,omitempty"`
		}{Result: Result{Status: run.Status}, RunID: run.RunID, AttemptID: run.AttemptID,
			Completed: run.CompletedChunks, Rows: run.LoadedRows, UnknownChunks: run.UnknownChunks}
		if len(run.UnknownChunks) > 0 {
			result.ChunkOutcome = "UNKNOWN"
		}
		if err != nil && (!interrupted(err) || failure.Classify(err) == failure.Uncertain) {
			result.ErrorClass = failure.Classify(err)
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

func interrupted(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, operation.ErrStopping)
}

// Never pass driver, filesystem or decoder messages through to the operator.
func transferError(log io.Writer, err error, fallback int) int {
	code, msg := fallback, "unable to complete database operation"
	kind := failure.Classify(err)
	if errors.Is(err, failure.ErrContinuity) {
		fmt.Fprintln(log, "source continuity lost. Restart from a new consistent source or use a completed verified package.")
	}
	var preflight *capture.PreflightError
	switch {
	case kind == failure.Uncertain:
		code, msg = Unknown, "target outcome or controller ownership requires reconciliation"
	case kind == failure.Integrity:
		code, msg = Unsafe, "artifact, identity, receipt, source content or approval mismatch"
	case errors.Is(err, failure.ErrContinuity):
		code, msg = Blocked, "direct transfer stopped"
	case errors.As(err, &preflight):
		code, msg = Blocked, preflight.Error()
	case errors.Is(err, capture.ErrMemory):
		code, msg = Blocked, capture.ErrMemory.Error()
	case errors.Is(err, capture.ErrChunkLimit):
		code, msg = Blocked, capture.ErrChunkLimit.Error()
	case errors.Is(err, spool.ErrLimit):
		code, msg = Blocked, spool.ErrLimit.Error()
	case errors.Is(err, multiset.ErrBudget):
		code, msg = Blocked, multiset.ErrBudget.Error()
	case errors.Is(err, deploy.ErrPrivilege):
		code, msg = Blocked, deploy.ErrPrivilege.Error()
	case errors.Is(err, deploy.ErrNotReady):
		code, msg = Blocked, "prerequisite functions require an exclusive target namespace"
	case errors.Is(err, deploy.ErrAbsent):
		code, msg = Recoverable, "prerequisite function absent after creation. Check privileges and resume the same run"
	case errors.Is(err, load.ErrViewPrivilege):
		code, msg = Blocked, load.ErrViewPrivilege.Error()
	case errors.Is(err, load.ErrViewPreflight):
		code, msg = Blocked, load.ErrViewPreflight.Error()
	case errors.Is(err, load.ErrIndexPrivilege):
		code, msg = Blocked, load.ErrIndexPrivilege.Error()
	case errors.Is(err, load.ErrSequencePrivilege):
		code, msg = Blocked, load.ErrSequencePrivilege.Error()
	case errors.Is(err, load.ErrDependencyPrivilege):
		code, msg = Blocked, load.ErrDependencyPrivilege.Error()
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
	case kind == failure.Resource:
		code, msg = Blocked, "insufficient resources for this operation"
	case interrupted(err):
		fmt.Fprintln(log, "interrupted")
		return Interrupted
	}
	fmt.Fprintln(log, "class="+string(kind), msg)
	return code
}
