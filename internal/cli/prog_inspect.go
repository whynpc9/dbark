package cli

import (
	"context"
	"fmt"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/source"
)

// progInspect reads the source catalog. Definitions stay in memory: only
// their hashes reach the inventory.
func progInspect(c *progCall) int {
	path := c.flags.String("config", "", "migration YAML")
	if !c.parse(0, 0) || *path == "" {
		return c.misuse()
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	result, code := c.readSource(cfg)
	if code != OK {
		return code
	}
	c.creates = true
	if err := c.lockRoot(locks.Exclusive); err != nil {
		return c.fail(err, Unsafe)
	}
	root, err := workspace.Publish(c.dir, result.Inventory)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	kinds := map[string]int{}
	disagree := 0
	for _, o := range result.Objects {
		kinds[o.Kind]++
		for _, d := range o.Dependencies {
			if d.Disagrees() {
				disagree++
			}
		}
	}
	code = OK
	if !result.Complete {
		code = Blocked
	}
	text := fmt.Sprintf("%s: %d objects, inventory %s\n", result.Status, len(result.Objects), result.InventoryHash)
	for _, g := range result.Gaps {
		text += fmt.Sprintf("incomplete: %s %s\n", g.Scope, g.Reason)
	}
	for _, g := range result.NotInspected {
		text += fmt.Sprintf("not inspected: %s %s\n", g.Scope, g.Reason)
	}
	return c.emit(struct {
		Status        string         `json:"status"`
		RunID         string         `json:"run_id"`
		InventoryHash string         `json:"inventory_hash"`
		Complete      bool           `json:"inventory_complete"`
		Gaps          []catalog.Gap  `json:"permission_gaps"`
		NotInspected  []catalog.Gap  `json:"not_inspected"`
		Objects       int            `json:"object_count"`
		Kinds         map[string]int `json:"kinds"`
		Disagreements int            `json:"dependency_disagreements"`
	}{result.Status, root.RunID, result.InventoryHash, result.Complete, result.Gaps, result.NotInspected, len(result.Objects), kinds, disagree}, text, code)
}

// readSource inspects the configured source within its schemas.
func (c *progCall) readSource(cfg config.Config) (inventory.Result, int) {
	none := inventory.Result{}
	if !plan.Supports(cfg.Source.Kind, cfg.Target.Kind) || !inventory.Supports(cfg.Source.Kind) {
		fmt.Fprintln(c.stderr, "unsupported source and target combination for programs")
		return none, Blocked
	}
	dsn, err := cfg.Source.Resolve()
	if err != nil {
		fmt.Fprintln(c.stderr, "cannot resolve source credential")
		return none, Usage
	}
	db, err := source.Open(cfg.Source.Kind, dsn, cfg.Source.CAFile)
	if err != nil {
		fmt.Fprintln(c.stderr, "invalid source URL or trust root")
		return none, Usage
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(c.ctx, progTimeout)
	defer cancel()
	fmt.Fprintln(c.stderr, "reading program definitions from the source catalog")
	result, err := inventory.Inspect(ctx, db, cfg.Source.Kind, cfg.Source.Schemas)
	if err != nil {
		if source.IsCertificateError(cfg.Source.Kind, err) {
			fmt.Fprintln(c.stderr, "source TLS verification failed")
			return none, Unsafe
		}
		fmt.Fprintln(c.stderr, "cannot read source catalog or verify source session")
		return none, Blocked
	}
	return result, OK
}
