package load

import (
	"context"
	"errors"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/plan"
)

var ErrDependencyPrivilege = errors.New("cleanup of retired stages requires SELECT on SYS.DBA_DEPENDENCIES")

// Cleanup is restricted to runs whose data, DDL and publication are all
// settled. The mutable cache can veto deletion but never grant authority.
type Cleanup struct {
	Dir      string
	Binding  Binding
	Plan     plan.Plan
	Manifest capture.Manifest
	Status   string
}

type RetiredData struct {
	Generation
	Rows int64 `json:"rows"`
}

// Cleaner has no interface for dropping objects, resuming an active
// generation, or reusing old receipts. The callback is invoked with the
// approved tables locked, after a second independent inventory.
type Cleaner interface {
	InspectCleanup(context.Context, Cleanup) ([]RetiredData, error)
	ClearRetired(context.Context, Cleanup, []RetiredData, func() error) error
	Close() error
}
