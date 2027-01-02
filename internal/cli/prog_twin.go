package cli

import (
	"context"
	"fmt"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/twin"
)

// progTwinInit is an operator command. Only someone who can reach production
// can show that the twin is another database.
func progTwinInit(c *progCall) int {
	path := c.flags.String("config", "", "migration YAML with programs.twin")
	if !c.parse(0, 0) || *path == "" {
		return c.misuse()
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	if cfg.Programs == nil || cfg.Programs.Twin == nil {
		fmt.Fprintln(c.stderr, "the configuration has no programs.twin section")
		return Usage
	}
	root, err := c.openRoot(locks.Exclusive)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	if cfg.Source.Kind != root.Inventory.Source.Kind {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	ctx, cancel := context.WithTimeout(c.ctx, progTimeout)
	defer cancel()
	fmt.Fprintln(c.stderr, "checking that the twin is not the production source")
	reg, err := twin.Register(ctx, root, cfg.Source, *cfg.Programs.Twin)
	if err != nil {
		return c.fail(err, Blocked)
	}
	return c.emit(struct {
		Status string `json:"status"`
		twin.Registration
	}{"twin_registered", reg}, "registered source twin "+reg.Twin.Database, OK)
}
