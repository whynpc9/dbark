package target

import (
	"context"
	"errors"

	"github.com/whynpc9/dbark/internal/profile"
)

var ErrDSN = errors.New("expected a dedicated loopback test database")

// Options carries URLs for one server. Sandbox and Business are empty, or
// both name the fixed test accounts that the administrator prepared for the
// program checks. Without them the profile is restricted for programs.
type Options struct {
	DSN, Sandbox, Business string
	CAFile                 string
	ValueBytes             int
}

// Probe runs an opt-in destructive test with synthetic data. The bool says
// whether the full target contract, including transport security, passed.
type Probe func(ctx context.Context, o Options) (*profile.Report, bool, error)
