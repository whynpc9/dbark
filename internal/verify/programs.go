package verify

import (
	"context"
	"errors"
	"reflect"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
)

func matchedPrerequisites(p plan.Plan, inventory Inventory) bool {
	if p.Prerequisites == nil {
		return len(inventory.Prerequisites) == 0
	}
	if len(inventory.Prerequisites) == 0 || len(inventory.Prerequisites) != len(p.Prerequisites.Units) {
		return false
	}
	physical := make(map[int64]bool, len(inventory.Prerequisites))
	for _, u := range p.Prerequisites.Units {
		id := inventory.Prerequisites[u.StableID]
		if id <= 0 || physical[id] {
			return false
		}
		physical[id] = true
	}
	return true
}

func prerequisiteChecklist(p plan.Plan, verified bool) *deploy.Checklist {
	if p.Prerequisites == nil {
		return nil
	}
	b := p.Prerequisites
	d := deploy.Plan{Hash: b.Hash, Contract: deploy.Contract{RunID: b.RunID}}
	for _, u := range b.Units {
		d.Objects = append(d.Objects, deploy.Object{StableID: u.StableID, Kind: u.Kind, Final: deploy.Blocked, ReviewHash: u.ReviewHash,
			Mode: u.Conditions.Mode, Warning: u.Conditions.Warning, CatalogVersion: u.Conditions.Catalog, Differences: u.Conditions.Differences})
	}
	return d.Checklist(verified)
}

// A verifier can only inspect the program scope authenticated in this run.
// The separate deployment entry point needs freshly authorized statements.
type programTarget interface {
	BeginPrograms(context.Context, load.Binding, plan.Plan, capture.Manifest, *deploy.Proof, *deploy.Request, func(*deploy.Proof) error) (*deploy.Proof, error)
	InstallPrograms(context.Context, load.Binding, plan.Plan, capture.Manifest, *deploy.Request, func() error) error
}

// AttachPrograms also lets cleanup check the exact live scope. No proof
// means the original strict, data-only inventory, including the step count.
func AttachPrograms(dst any, proof *deploy.Proof) error {
	if proof == nil {
		return nil
	}
	t, ok := dst.(interface{ UsePrograms(*deploy.Proof) })
	if !ok {
		return artifact.ErrInvalid
	}
	t.UsePrograms(proof)
	return nil
}

func begin(ctx context.Context, dir, env string, run load.Run, b load.Binding, p plan.Plan, m capture.Manifest, dst Target, request *deploy.Request) (*deploy.Proof, error) {
	stored, err := deploy.Read(dir, env, b, p)
	if err != nil {
		return nil, err
	}
	if request == nil {
		if err := AttachPrograms(dst, stored); err != nil {
			return nil, err
		}
		return stored, dst.BeginVerification(ctx, b)
	}
	target, ok := dst.(programTarget)
	if !ok || request.Plan.Validate(b, p) != nil || stored != nil && request.Plan.Hash != stored.Plan.Hash || request.Load == nil || request.Started == nil || request.Observed == nil || request.Check == nil {
		return nil, artifact.ErrInvalid
	}
	if err := request.Check(); err != nil {
		return nil, err
	}
	// This callback is required for the first PENDING transaction, even if a
	// process was killed between writing the proof and committing the rows.
	admit := func(proof *deploy.Proof) error {
		if run.Status != "READY_FOR_CUTOVER" || !run.ReadyForCutover {
			return deploy.ErrNotReady
		}
		root, err := artifact.PrivateRoot(dir, false)
		if err != nil {
			return err
		}
		defer root.Close()
		if _, err := ReviewDetails(root, env, run); err != nil {
			return errors.Join(deploy.ErrNotReady, err)
		}
		old, err := ReadDetails(dir, env, run)
		if err != nil || old.Level != "full" || !old.ReadyForCutover || old.ScopeReport == nil || !old.ScopeComplete ||
			!old.Coverage.ExactTargetScope || old.Coverage.Matched != old.Coverage.Approved || len(old.Unverified) != 0 || old.Programmability != nil || !reflect.DeepEqual(old.Prerequisites, prerequisiteChecklist(p, true)) {
			return deploy.ErrNotReady
		}
		if stored != nil {
			return nil
		}
		return proof.Store(dir, env, b, p)
	}
	return target.BeginPrograms(ctx, b, p, m, stored, request, admit)
}
