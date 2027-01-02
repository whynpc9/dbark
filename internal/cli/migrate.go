package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

type migrationResult struct {
	Result
	Stage         string   `json:"stage"`
	PlanHash      string   `json:"plan_hash,omitempty"`
	CaptureHash   string   `json:"capture_hash,omitempty"`
	RunID         string   `json:"run_id,omitempty"`
	Conclusion    string   `json:"conclusion,omitempty"`
	UnknownChunks []string `json:"unknown_chunks,omitempty"`
}

// Once a package is sealed, the remaining stages never need the source.
func migrationConfig(path, archive string) (config.Config, error) {
	if archive != "" && capture.HasSeal(archive) {
		return config.LoadOffline(path)
	}
	return config.Load(path)
}

// Each invocation emits one result. Stage stdout is only a summary. All
// permissions to advance come from approved files and the actual target.
func migrate(ctx context.Context, args []string, stdout, stderr io.Writer) (code int) {
	f := flag.NewFlagSet("migrate", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	configFile := f.String("config", "migration.yaml", "runtime configuration")
	work := f.String("work-dir", "", "private workflow directory")
	proof := f.String("freeze-evidence", "freeze.json", "current freeze evidence")
	archive := f.String("package-out", "", "optional complete package")
	approved := f.String("expected-plan-hash", "", "approved plan digest")
	captured := f.String("expected-capture-hash", "", "approved capture digest")
	yes := f.Bool("yes", false, "confirm target writes")
	if f.Parse(args) != nil || f.NArg() != 0 || *work == "" || *configFile == "" || *proof == "" {
		fmt.Fprintln(stderr, "usage: dbark migrate --work-dir DIR [--config FILE] [--freeze-evidence FILE] [--package-out DIR] [--expected-plan-hash HASH] [--expected-capture-hash HASH] [--yes]")
		return Usage
	}
	result := migrationResult{}
	enter := func(stage string) {
		result.Stage = stage
		operation.Stage(ctx, stage)
	}
	enter("check-config")
	defer func() {
		if result.Status == "" {
			result.Status = "FAILED"
		}
		if code != OK {
			result.ReadyForCutover = false
		}
		if json.NewEncoder(stdout).Encode(result) != nil && code == OK {
			code = Unsafe
		}
	}()
	c, err := migrationConfig(*configFile, *archive)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Usage
	}
	if !plan.Supports(c.Source.Kind, c.Target.Kind) {
		fmt.Fprintln(stderr, "unsupported source and target combination")
		return Blocked
	}
	dir := filepath.Join(*work, "run")
	invPath := filepath.Join(*work, "inventory.json")
	planDir := filepath.Join(*work, "plan")
	planPath := filepath.Join(planDir, "plan.json")
	capturePath := filepath.Join(*work, "capture.json")
	if *archive != "" && (!capture.SeparatePaths(*archive, dir, invPath, planDir, capturePath) ||
		!capture.SeparatePaths(dir, *archive) || !capture.SeparatePaths(planDir, *archive) ||
		!capture.SeparatePaths(invPath, *archive) || !capture.SeparatePaths(capturePath, *archive)) {
		fmt.Fprintln(stderr, "package directory must be separate from migration artifacts")
		return Usage
	}
	root, err := artifact.PrivateRoot(*work, true)
	if err != nil {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	defer root.Close()
	exists := func(name string) bool { _, err := root.Lstat(name); return !errors.Is(err, os.ErrNotExist) }
	// A previous attempt may have an unresolved commit or DDL. Never create a
	// replacement run or turn migrate --yes into implicit recovery.
	if exists("run") {
		enter("apply")
		fmt.Fprintln(stderr, "existing run. Inspect status and use explicit resume or verify")
		if run, err := load.Read(dir); err == nil {
			if len(run.UnknownChunks) != 0 || run.Status == "RECOVERY_REQUIRED" {
				result.Status = "RECOVERY_REQUIRED"
				return Unknown
			}
			if run.Status == "PAUSED" {
				result.Status = "PAUSED"
				return Recoverable
			}
		}
		return Unsafe
	}
	enter("inspect")
	if !exists("inventory.json") {
		if exists("plan") || exists("capture.json") {
			return Unsafe
		}
		if _, code := writeInventory(ctx, c, invPath, stderr); code != OK {
			return code
		}
	}
	inv, err := catalog.Read(invPath)
	if err != nil {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	if !inv.Complete {
		result.Status = inv.Status
		return Blocked
	}
	enter("plan")
	report, err := profile.Read(c.Target.ProfileFile)
	if err != nil {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	p, err := plan.Build(inv, c, report)
	if err != nil {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	result.PlanHash = p.PlanHash
	if exists("plan") {
		st, err := root.Lstat("plan")
		if err != nil || !st.IsDir() {
			return Unsafe
		}
		existing, err := plan.Read(planPath, p.PlanHash)
		if err != nil || existing.Executable != p.Executable {
			fmt.Fprintln(stderr, "existing plan or DDL differs. Use a fresh work directory to replan")
			return Unsafe
		}
	} else {
		if exists("capture.json") {
			return Unsafe
		}
		if code := publishPlan(p, planDir, io.Discard, stderr); code != OK {
			if code == Blocked {
				result.Status = p.Status
			}
			return code
		}
	}
	if !p.Executable {
		result.Status = p.Status
		return Blocked
	}
	if *approved == "" {
		result.Status = "PLAN_APPROVAL_REQUIRED"
		fmt.Fprintln(stderr, "review plan.json and ddl.sql, then supply --expected-plan-hash")
		return Blocked
	}
	if *approved != p.PlanHash {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	enter("capture")
	if !exists("capture.json") {
		capArgs := []string{"capture", "--config", *configFile, "--plan", planPath, "--expected-plan-hash", *approved, "--freeze-evidence", *proof, "--out", capturePath}
		if *archive != "" {
			capArgs = append(capArgs, "--package-out", *archive)
		}
		if code := transfer(ctx, capArgs, io.Discard, stderr); code != OK {
			return code
		}
	}
	key, err := capture.Key(c.Security.EncryptionKeyEnv)
	if err != nil {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	header, err := capture.Review(capturePath, p, key)
	if err != nil {
		return transferError(stderr, err, Unsafe)
	}
	result.CaptureHash = header.CaptureHash
	if *captured == "" {
		result.Status = "CAPTURE_APPROVAL_REQUIRED"
		fmt.Fprintln(stderr, "review capture, then supply --expected-capture-hash")
		return Blocked
	}
	if *captured != header.CaptureHash {
		return transferError(stderr, artifact.ErrInvalid, Unsafe)
	}
	enter("apply")
	if !*yes {
		result.Status = "CONFIRMATION_REQUIRED"
		fmt.Fprintln(stderr, "confirm the approved target writes with --yes")
		return Blocked
	}
	common := []string{"--config", *configFile, "--run-dir", dir}
	if *archive != "" {
		common = append(common, "--package", *archive)
	} else {
		common = append(common, "--plan", planPath, "--capture", capturePath, "--freeze-evidence", *proof)
	}
	var summary bytes.Buffer
	apply := append([]string{"apply", "--expected-plan-hash", *approved, "--expected-capture-hash", *captured, "--yes"}, common...)
	code = transfer(ctx, apply, &summary, stderr)
	if summary.Len() > 0 && json.Unmarshal(summary.Bytes(), &result) != nil {
		return Unsafe
	}
	if code != OK {
		return code
	}
	if result.Status != "DATA_LOADED" || result.RunID == "" {
		return Unsafe
	}
	enter("verify")
	result.Status = ""
	summary.Reset()
	code = verifyRun(ctx, common, &summary, stderr)
	if summary.Len() > 0 && json.Unmarshal(summary.Bytes(), &result) != nil {
		return Unsafe
	}
	if code == OK && result.Status == "" {
		return Unsafe
	}
	return code
}
