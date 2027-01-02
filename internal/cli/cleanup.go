package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/verify"
)

type cleanupInventory struct {
	RunID        string               `json:"run_id"`
	BindingHash  string               `json:"binding_hash"`
	TargetStatus string               `json:"target_status"`
	Generations  []load.RetiredData   `json:"generations"`
	Files        []verify.DetailsFile `json:"files"`
}

// No live source or freeze extension is required to release retired data.
// Read the exact approved contract but never follow a path from the ledger.
func (paths runFiles) cleanupInputs(ctx context.Context, c config.Config, b load.Binding) (load.Cleanup, error) {
	in := load.Cleanup{Dir: paths.dir, Binding: b}
	run, err := load.Read(paths.dir)
	if err != nil || run.Identity != b.Identity || !slices.Equal(run.Tables, b.Tables) {
		return in, artifact.ErrInvalid
	}
	if len(run.UnknownChunks) > 0 || run.Status == "RECOVERY_REQUIRED" {
		return in, load.ErrUnknown
	}
	in.Status = run.Status
	if paths.archive != "" {
		src, m, err := capture.OpenPackage(ctx, c, paths.archive, b.PlanHash, b.CaptureHash)
		if err != nil {
			return in, err
		}
		defer src.Close()
		in.Plan, in.Manifest = src.Plan, m
	} else {
		in.Plan, in.Manifest, err = paths.standalone(c, b.Identity)
		if err != nil {
			return in, err
		}
	}
	return in, run.ValidateInputs(in.Plan, in.Manifest)
}

func cleanup(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var paths runFiles
	paths.flags(f, false)
	f.StringVar(&paths.archive, "package", "", "sealed offline package")
	f.StringVar(&paths.plan, "plan", "", "approved plan")
	f.StringVar(&paths.capture, "capture", "", "standalone capture")
	dry := f.Bool("dry-run", false, "only list eligible data")
	details := f.Bool("include-verify-details", false, "also purge the authenticated encrypted details of a successful verification")
	yes := f.Bool("yes", false, "confirm the exact dry-run inventory")
	expected := f.String("expected-cleanup-hash", "", "approved dry-run inventory digest")
	err := f.Parse(args)
	explicitDry := false
	f.Visit(func(v *flag.Flag) {
		if v.Name == "dry-run" {
			explicitDry = true
		}
	})
	if err != nil || f.NArg() != 0 || paths.dir == "" || paths.config == "" || paths.archive != "" && !paths.valid(f) ||
		explicitDry && (!*dry || *yes) || *yes != (*expected != "") {
		fmt.Fprintln(stderr, "usage: dbark cleanup --run-dir DIR [--config FILE] [--package DIR | --plan FILE --capture FILE] [--include-verify-details] [--dry-run | --yes --expected-cleanup-hash SHA256]")
		return Usage
	}
	if len(adapters) == 0 {
		fmt.Fprintln(stderr, "cleanup requires a dm8 build")
		return Blocked
	}
	c, err := config.LoadOffline(paths.config)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Usage
	}
	openCleaner := adapters[c.Target.Kind].cleaner
	if openCleaner == nil {
		fmt.Fprintln(stderr, "cleanup requires a build with the configured target adapter")
		return Blocked
	}
	defer measureResources(c.Limits, stderr)()
	b, err := load.ReadBinding(paths.dir)
	if err != nil || b.Namespace != c.Target.Namespace {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	report, err := profile.Read(c.Target.ProfileFile)
	if err != nil || report.Profile.ID != b.ProfileID {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	in, err := paths.cleanupInputs(ctx, c, b)
	if err != nil {
		return transferError(stderr, err, Unsafe)
	}
	dst, err := openCleaner(ctx, c.Target, report)
	if err != nil {
		return transferError(stderr, err, Blocked)
	}
	defer dst.Close()
	proof, err := deploy.Read(paths.dir, c.Security.EncryptionKeyEnv, b, in.Plan)
	if err != nil || verify.AttachPrograms(dst, proof) != nil {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	actions, err := dst.InspectCleanup(ctx, in)
	if err != nil {
		return transferError(stderr, err, Recoverable)
	}
	inventory := cleanupInventory{b.RunID, b.Hash, in.Status, actions, []verify.DetailsFile{}}
	remove := func() error { return nil }
	if *details {
		root, err := artifact.PrivateRoot(paths.dir, false)
		if err != nil {
			return Unsafe
		}
		defer root.Close()
		run := load.Run{Identity: b.Identity, IdentityHash: b.IdentityHash, Status: in.Status}
		file, err := verify.ReviewDetails(root, c.Security.EncryptionKeyEnv, run)
		if err != nil {
			return transferError(stderr, artifact.ErrInvalid, Unsafe)
		}
		inventory.Files = append(inventory.Files, file)
		remove = func() error { return file.Remove(root, c.Security.EncryptionKeyEnv, run) }
	}
	hash, err := artifact.Hash(inventory)
	if err != nil {
		return Unsafe
	}
	result := struct {
		Result
		cleanupInventory
		DryRun bool   `json:"dry_run"`
		Hash   string `json:"cleanup_hash"`
	}{Result{Status: "CLEANUP_PREVIEW"}, inventory, true, hash}
	if *yes {
		if hash != *expected || json.NewEncoder(stderr).Encode(result) != nil {
			return transferError(stderr, artifact.ErrInvalid, Unsafe)
		}
		if err := dst.ClearRetired(ctx, in, actions, remove); err != nil {
			return transferError(stderr, err, Recoverable)
		}
		result.Status, result.DryRun = "CLEANED", false
	}
	if json.NewEncoder(stdout).Encode(result) != nil {
		return Unsafe
	}
	return OK
}
