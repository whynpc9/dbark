package target

import (
	"context"
	"errors"

	"github.com/whynpc9/dbark/internal/profile"
)

var ErrDSN = errors.New("expected a dedicated loopback test database")

// Probe runs an opt-in destructive test with synthetic data. The bool says
// whether the full target contract, including transport security, passed.
type Probe func(ctx context.Context, dsn, caFile string, valueBytes int) (*profile.Report, bool, error)
