package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
)

// progSandboxInit is an operator command. It needs the migration account and
// the witness account, because only an owner can prove that a refusal
// protected something.
func progSandboxInit(c *progCall) int {
	path := c.flags.String("config", "", "migration YAML with a programs section")
	if !c.parse(0, 0) || *path == "" {
		return c.misuse()
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	if cfg.Programs == nil {
		fmt.Fprintln(c.stderr, "the configuration has no programs section")
		return Usage
	}
	if err := c.lock(locks.Sandbox, locks.Exclusive); err != nil {
		return c.fail(err, Unsafe)
	}
	root, err := c.openRoot(locks.Exclusive)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	admit := adapters[cfg.Target.Kind].admit
	if admit == nil {
		fmt.Fprintln(c.stderr, "this command requires a build with the configured target adapter, such as -tags=dm8")
		return Blocked
	}
	report, code := c.boundProfile(cfg, root)
	if code != OK {
		return code
	}
	if old, err := sandbox.Load(root); err == nil && len(old.Objects) > 0 {
		return c.fail(sandbox.ErrInUse, Blocked)
	}
	ctx, cancel := context.WithTimeout(c.ctx, progTimeout)
	defer cancel()
	fmt.Fprintln(c.stderr, "checking that the sandbox account cannot leave its namespace")
	reg, err := admit(ctx, cfg, report)
	if err != nil {
		return c.fail(err, Blocked)
	}
	registry, err := sandbox.Register(root, reg)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	return c.emit(struct {
		Status string `json:"status"`
		sandbox.Registration
	}{"sandbox_registered", registry.Registration}, "registered sandbox "+registry.Identity.Namespace, OK)
}

// progSandboxCleanup previews by default. Removal needs the hash of exactly
// that preview, as in dbark cleanup.
func progSandboxCleanup(c *progCall) int {
	path := c.flags.String("config", "", "migration YAML with a programs section")
	yes := c.flags.Bool("yes", false, "confirm the exact preview")
	expected := c.flags.String("expected-cleanup-hash", "", "hash of the preview")
	if !c.parse(0, 0) || *path == "" || *yes != (*expected != "") {
		return c.misuse()
	}
	cfg, err := config.LoadSandbox(*path)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	if err := c.lock(locks.Sandbox, locks.Exclusive); err != nil {
		return c.fail(err, Unsafe)
	}
	root, err := c.openRoot(locks.Shared)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	registry, err := sandbox.Load(root)
	if err != nil {
		return c.fail(err, Blocked)
	}
	ctx, cancel := context.WithTimeout(c.ctx, progTimeout)
	defer cancel()
	target, code := c.openSandbox(ctx, cfg, root)
	if code != OK {
		return code
	}
	defer target.Close()
	inv, err := registry.Preview(ctx, target)
	if err != nil {
		return c.fail(err, Blocked)
	}
	hash, err := artifact.Hash(inv)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	result := struct {
		Status string `json:"status"`
		sandbox.Inventory
		DryRun bool   `json:"dry_run"`
		Hash   string `json:"cleanup_hash"`
	}{"SANDBOX_CLEANUP_PREVIEW", inv, true, hash}
	if *yes {
		if hash != *expected || json.NewEncoder(c.stderr).Encode(result) != nil {
			return c.fail(artifact.ErrInvalid, Unsafe)
		}
		if err := registry.Remove(ctx, target, inv); err != nil {
			return c.fail(err, Recoverable)
		}
		result.Status, result.DryRun = "SANDBOX_CLEANED", false
	}
	text := fmt.Sprintf("%s: %d registered objects, %d unregistered, hash %s\n", result.Status, len(inv.Objects), len(inv.Unregistered), hash)
	for _, o := range inv.Objects {
		text += fmt.Sprintf("  %s %q\n", o.Kind, o.Name)
	}
	for _, o := range inv.Unregistered {
		text += fmt.Sprintf("  not ours, kept: %s %q\n", o.Kind, o.Name)
	}
	return c.emit(result, text, OK)
}
