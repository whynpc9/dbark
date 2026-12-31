package cli

import (
	"context"
	"encoding/json"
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
)

var (
	openRecovery func(context.Context, config.Target, profile.Report) (load.Destination, error)
	openObserver func(context.Context, config.Target, profile.Report) (load.Observer, error)
)

type runFiles struct {
	dir, config, plan, capture, proof string
}

func (paths *runFiles) flags(f *flag.FlagSet, source bool) {
	f.StringVar(&paths.dir, "run-dir", "", "existing migration run")
	f.StringVar(&paths.config, "config", "migration.yaml", "runtime configuration")
	if source {
		f.StringVar(&paths.proof, "freeze-evidence", "freeze.json", "current freeze evidence")
		f.StringVar(&paths.plan, "plan", "", "plan.json")
		f.StringVar(&paths.capture, "capture", "", "sealed capture")
	}
}

func (paths runFiles) inputs(ctx context.Context, log io.Writer, c config.Config, id load.Identity) (*capture.Reader, capture.Manifest, int) {
	base := filepath.Dir(filepath.Clean(paths.dir))
	if paths.plan == "" {
		paths.plan = filepath.Join(base, "plan", "plan.json")
	}
	if paths.capture == "" {
		paths.capture = filepath.Join(base, "capture.json")
	}
	p, err := plan.Read(paths.plan, id.PlanHash)
	if err != nil || !p.Executable {
		fmt.Fprintln(log, "invalid or blocked plan")
		return nil, capture.Manifest{}, Unsafe
	}
	key, err := capture.Key(c.Security.EncryptionKeyEnv)
	if err != nil {
		fmt.Fprintln(log, "invalid artifact key")
		return nil, capture.Manifest{}, Unsafe
	}
	m, err := capture.Read(paths.capture, p, id.CaptureHash, key)
	if err != nil {
		fmt.Fprintln(log, "invalid capture or approval")
		return nil, capture.Manifest{}, Unsafe
	}
	fmt.Fprintln(log, "checking source epoch, approved schema and target ownership")
	src, err := capture.Open(ctx, c, p, paths.proof)
	if err != nil {
		return nil, capture.Manifest{}, transferError(log, err, Blocked)
	}
	if err := src.CheckEpoch(m.Epoch); err != nil {
		src.Close()
		return nil, capture.Manifest{}, transferError(log, err, Unsafe)
	}
	return src, m, OK
}

func recovery(args []string, stdout, stderr io.Writer) int {
	resume := args[0] == "resume"
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var paths runFiles
	paths.flags(f, resume)
	format := f.String("format", "json", "output format")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || paths.dir == "" || paths.config == "" ||
		*format != "json" || resume && paths.proof == "" {
		fmt.Fprintln(stderr, "expected --run-dir DIR [--config FILE] [--format json]")
		return Usage
	}
	if openRecovery == nil || openObserver == nil {
		fmt.Fprintln(stderr, "resume and status require a dm8 build")
		return Blocked
	}
	c, err := config.Load(paths.config)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Usage
	}
	b, err := load.ReadResumeBinding(paths.dir)
	if err != nil || c.Target.Kind != "dm8" || c.Target.Namespace != b.Namespace {
		fmt.Fprintln(stderr, "invalid recovery binding or target")
		return Unsafe
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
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
