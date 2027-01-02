package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

type runFiles struct {
	dir, config, plan, capture, proof, archive string
}

func (paths *runFiles) flags(f *flag.FlagSet, source bool) {
	f.StringVar(&paths.dir, "run-dir", "", "existing migration run")
	f.StringVar(&paths.config, "config", "migration.yaml", "runtime configuration")
	if source {
		f.StringVar(&paths.archive, "package", "", "sealed offline package")
		f.StringVar(&paths.proof, "freeze-evidence", "freeze.json", "current freeze evidence")
		f.StringVar(&paths.plan, "plan", "", "plan.json")
		f.StringVar(&paths.capture, "capture", "", "sealed capture")
	}
}

func validSourceFlags(f *flag.FlagSet, archive, planPath, capturePath, proof string) bool {
	if archive == "" {
		return proof != ""
	}
	if planPath != "" || capturePath != "" {
		return false
	}
	valid := true
	f.Visit(func(v *flag.Flag) {
		if v.Name == "freeze-evidence" || v.Name == "plan" || v.Name == "capture" {
			valid = false
		}
	})
	return valid
}

func (paths runFiles) valid(f *flag.FlagSet) bool {
	return validSourceFlags(f, paths.archive, paths.plan, paths.capture, paths.proof)
}

func (paths runFiles) loadConfig(status bool) (config.Config, error) {
	if status || paths.archive != "" {
		return config.LoadOffline(paths.config)
	}
	return config.Load(paths.config)
}

func (paths runFiles) inputs(ctx context.Context, log io.Writer, c config.Config, id load.Identity) (*capture.Reader, capture.Manifest, int) {
	if paths.archive != "" {
		src, m, err := capture.OpenPackage(ctx, c, paths.archive, id.PlanHash, id.CaptureHash)
		if err != nil {
			return nil, capture.Manifest{}, transferError(log, err, Unsafe)
		}
		return src, m, OK
	}
	p, m, err := paths.standalone(c, id)
	if err != nil {
		fmt.Fprintln(log, "invalid plan, standalone capture, key or approval")
		return nil, capture.Manifest{}, Unsafe
	}
	fmt.Fprintln(log, "checking source epoch, approved schema and target ownership")
	src, err := capture.OpenRun(ctx, c, p, paths.proof, paths.dir, m.Epoch)
	if err != nil {
		return nil, capture.Manifest{}, transferError(log, err, Blocked)
	}
	if err := src.AttachSpools(ctx, c, m); err != nil {
		src.Close()
		return nil, capture.Manifest{}, transferError(log, err, Unsafe)
	}
	return src, m, OK
}

// Authenticating the sealed artifacts never requires a source connection.
func (paths runFiles) standalone(c config.Config, id load.Identity) (plan.Plan, capture.Manifest, error) {
	base := filepath.Dir(filepath.Clean(paths.dir))
	if paths.plan == "" {
		paths.plan = filepath.Join(base, "plan", "plan.json")
	}
	if paths.capture == "" {
		paths.capture = filepath.Join(base, "capture.json")
	}
	p, err := plan.Read(paths.plan, id.PlanHash)
	if err != nil || !p.Executable || p.Unlock(c.Security.EncryptionKeyEnv) != nil {
		return plan.Plan{}, capture.Manifest{}, artifact.ErrInvalid
	}
	key, err := capture.Key(c.Security.EncryptionKeyEnv)
	if err != nil {
		return plan.Plan{}, capture.Manifest{}, artifact.ErrInvalid
	}
	m, err := capture.Read(paths.capture, p, id.CaptureHash, key)
	if err != nil || m.Offline() {
		return plan.Plan{}, capture.Manifest{}, artifact.ErrInvalid
	}
	return p, m, nil
}

func recovery(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	resume := args[0] == "resume"
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var paths runFiles
	paths.flags(f, resume)
	format := f.String("format", "json", "output format")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || paths.dir == "" || paths.config == "" ||
		*format != "json" || resume && !paths.valid(f) {
		fmt.Fprintln(stderr, "expected --run-dir DIR [--config FILE] [--format json]")
		return Usage
	}
	if len(adapters) == 0 {
		fmt.Fprintln(stderr, "requires a dm8, kingbasees or oceanbase build")
		return Blocked
	}
	c, err := paths.loadConfig(!resume)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Usage
	}
	openRecovery := adapters[c.Target.Kind].recovery
	openObserver := adapters[c.Target.Kind].observer
	if openRecovery == nil || openObserver == nil {
		fmt.Fprintln(stderr, "resume and status require a build with the configured target adapter")
		return Blocked
	}
	b, err := load.ReadResumeBinding(paths.dir)
	if err != nil || c.Target.Namespace != b.Namespace {
		fmt.Fprintln(stderr, "invalid recovery binding or target")
		return Unsafe
	}
	if !resume {
		report, err := profile.Read(c.Target.ProfileFile)
		if err != nil || report.Profile.ID != b.ProfileID {
			fmt.Fprintln(stderr, "invalid target profile")
			return Unsafe
		}
		dst, err := openObserver(ctx, c.Target, report)
		if err != nil {
			return transferError(stderr, err, Blocked)
		}
		defer dst.Close()
		s, err := load.Observe(ctx, paths.dir, b, dst)
		if err != nil {
			return transferError(stderr, err, Recoverable)
		}
		if json.NewEncoder(stdout).Encode(s) != nil {
			return Unsafe
		}
		return OK
	}
	defer measureResources(c.Limits, stderr)()
	src, sealed, code := paths.inputs(ctx, stderr, c, b.Identity)
	if code != OK {
		return code
	}
	defer src.Close()
	dst, err := openRecovery(ctx, c.Target, src.Profile)
	if err != nil {
		return transferError(stderr, err, Blocked)
	}
	defer dst.Close()
	fmt.Fprintln(stderr, "reconciling committed receipts and outstanding claims")
	run, err := load.Resume(ctx, paths.dir, b, src, sealed, dst)
	return loadResult(stdout, stderr, run, err)
}
