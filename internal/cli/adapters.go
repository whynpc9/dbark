package cli

import (
	"context"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/verify"
)

// Tagged builds register their target factories here. The untagged CLI
// can still inspect, plan and capture without a target driver.
type targetAdapter struct {
	destination func(context.Context, config.Target, profile.Report, plan.Plan) (load.Destination, error)
	recovery    func(context.Context, config.Target, profile.Report) (load.Destination, error)
	observer    func(context.Context, config.Target, profile.Report) (load.Observer, error)
	verifier    func(context.Context, config.Target, profile.Report) (verify.Target, error)
	cleaner     func(context.Context, config.Target, profile.Report) (load.Cleaner, error)
	// Only targets that prog can compile on set these.
	sandbox func(context.Context, config.Config, profile.Report) (sandbox.Target, error)
	admit   func(context.Context, config.Config, profile.Report) (sandbox.Registration, error)
}

var adapters = map[string]targetAdapter{}
