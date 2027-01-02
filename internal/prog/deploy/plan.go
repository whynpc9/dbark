// Package deploy binds a program plan to the approved data plan and the
// exact signatures, catalog contracts and source evidence of one prog run.
package deploy

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/bundle"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/review"
)

const (
	PlanVersion = 3
	AfterFull   = "after_full"
	Verified    = "migrated_verified"
	Blocked     = "blocked"
	Excluded    = "excluded_approved"
	Moved       = "moved_to_app"
)

var (
	ErrAbsent     = errors.New("absent: routine not found after creation. Check privileges and resume the same deployment")
	ErrEmpty      = errors.New("no approved programs to deploy")
	ErrDependency = bundle.ErrDependency
	ErrConflict   = errors.New("conflicting: a target name or catalog entry does not belong to this deployment")
	ErrIncomplete = errors.New("program deployment is incomplete. Resume prog deploy with the same plan before verification")
	ErrNotReady   = errors.New("the run needs full verification and an exclusive target before deployment")
	ErrPrivilege  = errors.New("the target account lacks permission to create a routine")
)

// Unit carries no executable SQL. Each use must reopen the signed object.
type Unit struct {
	Trigger       *difftest.TriggerEvidence `json:"trigger,omitempty"`
	Conditions    disposition.Conditions    `json:"release_conditions"`
	StableID      string                    `json:"stable_id"`
	Kind          string                    `json:"kind"`
	Name          string                    `json:"target_name"`
	Needs         []string                  `json:"depends_on"`
	TargetSQLHash string                    `json:"target_sql_hash"`
	ReviewHash    string                    `json:"review_hash"`
	ApprovalHash  string                    `json:"approval_hash"`
	Signer        string                    `json:"signer_sha256"`
	Approver      string                    `json:"approver"`
	Method        string                    `json:"approval_method"`
	ReadbackHash  string                    `json:"readback_hash"`
}

// Object is safe for the public checklist. Never copy agent notes, reasons
// written by people, values, SQL, or credentials here.
type Object struct {
	Mode           string   `json:"verification_mode,omitempty"`
	Warning        string   `json:"warning,omitempty"`
	CatalogVersion int      `json:"catalog_version,omitempty"`
	StableID       string   `json:"stable_id"`
	Kind           string   `json:"kind"`
	Final          string   `json:"final_status"`
	Differences    []string `json:"approved_differences"`
	Pending        []string `json:"pending"`
	ReviewHash     string   `json:"review_hash,omitempty"`
}

type Contract struct {
	FormatVersion  int      `json:"format_version"`
	Phase          string   `json:"phase"`
	RunID          string   `json:"prog_run_id"`
	PlanHash       string   `json:"plan_hash"`
	InventoryHash  string   `json:"prog_inventory_hash"`
	TriageHash     string   `json:"triage_hash"`
	ProfileHash    string   `json:"capability_profile_hash"`
	TargetIdentity string   `json:"target_identity"`
	Namespace      string   `json:"namespace"`
	Units          []Unit   `json:"units"`
	DAG            []string `json:"dag"`
	Objects        []Object `json:"objects"`
}

type Plan struct {
	Contract
	Hash string `json:"prog_plan_hash"`
}

// Build sorts non-semantic order but preserves the exact execution order
// in the hash. The table plan must already be executable and reserve every
// routine as an independently approved exclusion from data transfer.
func Build(c Contract, p plan.Plan) (Plan, error) {
	if len(c.Units) == 0 {
		return Plan{}, ErrEmpty
	}
	if c.FormatVersion != PlanVersion || c.Phase != AfterFull || !p.Executable || p.Verification.Level != "full" ||
		p.Source.Kind != "sqlserver" || p.Target.Kind != "dm8" || p.Target.Namespace != c.Namespace ||
		c.ProfileHash != p.Target.ProfileID || c.PlanHash != p.PlanHash || c.RunID == "" ||
		!review.Digest(c.InventoryHash) || !review.Digest(c.TriageHash) || !review.Digest(c.TargetIdentity) {
		return Plan{}, artifact.ErrInvalid
	}
	if p.DeferredTriggers != nil {
		if _, err := p.Embedded(p.PlanHash); err != nil {
			return Plan{}, artifact.ErrInvalid
		}
	}
	entries := map[string]plan.Entry{}
	names := map[string]bool{}
	if p.Prerequisites != nil {
		for _, u := range p.Prerequisites.Units {
			key, err := plan.DM8ProgramKey(u.Name)
			if err != nil {
				return Plan{}, err
			}
			names[key] = true
		}
	}
	for _, o := range p.Objects {
		entries[o.StableID] = o
		if o.Decision != plan.Excluded && o.Names != nil {
			key, err := plan.DM8ProgramKey(o.PhysicalName())
			if err == nil {
				names[key] = true
			}
		}
	}
	c.Units = slices.Clone(c.Units)
	slices.SortFunc(c.Units, func(a, b Unit) int { return cmp.Compare(a.StableID, b.StableID) })
	units := map[string]Unit{}
	for i := range c.Units {
		u := &c.Units[i]
		e, ok := entries[u.StableID]
		routine := u.Kind == inventory.ScalarFunction && e.Kind == "sql_scalar_function" ||
			u.Kind == inventory.Procedure && e.Kind == "sql_stored_procedure" ||
			u.Kind == inventory.Trigger && e.Kind == "sql_trigger"
		if !ok || !routine || (u.Kind == inventory.Trigger) != (u.Trigger != nil) || e.Decision != plan.Excluded || !u.Conditions.Valid() ||
			e.Exclusion == nil || !e.Exclusion.Approved || e.Names == nil || u.Name != e.PhysicalName() ||
			!review.Digest(u.StableID) || !review.Digest(u.TargetSQLHash) || !review.Digest(u.ReviewHash) ||
			!review.Digest(u.ApprovalHash) || !review.Digest(u.Signer) || !review.Name(u.Approver) || u.Method != review.Interactive && u.Method != review.Signed ||
			!review.Digest(u.ReadbackHash) || u.Needs == nil {
			return Plan{}, artifact.ErrInvalid
		}
		key, err := plan.DM8ProgramKey(u.Name)
		if err != nil || names[key] {
			return Plan{}, ErrConflict
		}
		names[key] = true
		u.Needs = slices.Clone(u.Needs)
		slices.Sort(u.Needs)
		if len(slices.Compact(slices.Clone(u.Needs))) != len(u.Needs) {
			return Plan{}, ErrDependency
		}
		units[u.StableID] = *u
	}
	for _, u := range c.Units {
		for _, id := range u.Needs {
			dep, ok := units[id]
			if !ok || dep.Kind == inventory.Trigger && u.Kind != inventory.Trigger || u.Conditions.Mode == disposition.Tested && dep.Conditions.Mode != disposition.Tested {
				return Plan{}, ErrDependency
			}
		}
		if u.Kind == inventory.Trigger && !triggerUnit(u, p, entries, units) {
			return Plan{}, artifact.ErrInvalid
		}
	}
	c.Objects = slices.Clone(c.Objects)
	slices.SortFunc(c.Objects, func(a, b Object) int { return cmp.Compare(a.StableID, b.StableID) })
	for i, o := range c.Objects {
		if !review.Digest(o.StableID) || i > 0 && c.Objects[i-1].StableID == o.StableID || o.Pending == nil || o.Differences == nil {
			return Plan{}, artifact.ErrInvalid
		}
		if u, ok := units[o.StableID]; ok {
			if u.Kind != o.Kind || u.ReviewHash != o.ReviewHash || o.Final != Blocked ||
				o.Mode != u.Conditions.Mode || o.Warning != u.Conditions.Warning || o.CatalogVersion != u.Conditions.Catalog ||
				!slices.Equal(o.Differences, u.Conditions.Differences) || !slices.Equal(o.Pending, []string{"deployment_pending"}) {
				return Plan{}, artifact.ErrInvalid
			}
			delete(units, o.StableID)
		} else if o.Final != Blocked && o.Final != Excluded && o.Final != Moved || o.ReviewHash != "" ||
			o.Mode != "" || o.Warning != "" || o.CatalogVersion != 0 || len(o.Differences) != 0 {
			return Plan{}, artifact.ErrInvalid
		}
	}
	if len(units) != 0 {
		return Plan{}, artifact.ErrInvalid
	}
	var err error
	if c.DAG, err = schedule(c.Units); err != nil {
		return Plan{}, err
	}
	h, err := artifact.Hash(c)
	return Plan{c, h}, err
}

// Dependencies are edges between programs. Tables are already present
// through the approved data plan. Stable ids break ties within one wave.
func schedule(units []Unit) ([]string, error) {
	remaining := map[string]int{}
	calls := map[string][]string{}
	var ready, waiting, order []string
	kinds := map[string]string{}
	add := func(id string) {
		if kinds[id] == inventory.Trigger {
			waiting = append(waiting, id)
		} else {
			ready = append(ready, id)
		}
	}
	for _, u := range units {
		if _, duplicate := kinds[u.StableID]; duplicate || u.StableID == "" {
			return nil, ErrDependency
		}
		kinds[u.StableID] = u.Kind
	}
	for _, u := range units {
		remaining[u.StableID] = len(u.Needs)
		if len(u.Needs) == 0 {
			add(u.StableID)
		}
		for _, id := range u.Needs {
			if k, ok := kinds[id]; !ok || k == inventory.Trigger && u.Kind != inventory.Trigger {
				return nil, ErrDependency
			}
			calls[id] = append(calls[id], u.StableID)
		}
	}
	// Functions precede procedures in the same dependency wave. Queue
	// triggers separately until every non-trigger wave has completed.
	for len(ready)+len(waiting) > 0 {
		if len(ready) == 0 {
			ready, waiting = waiting, nil
		}
		slices.SortFunc(ready, func(a, b string) int {
			if kinds[a] != kinds[b] {
				if kinds[a] == inventory.Procedure {
					return 1
				}
				if kinds[b] == inventory.Procedure {
					return -1
				}
			}
			return cmp.Compare(a, b)
		})
		wave := ready
		ready = nil
		order = append(order, wave...)
		for _, id := range wave {
			for _, caller := range calls[id] {
				remaining[caller]--
				if remaining[caller] == 0 {
					add(caller)
				}
			}
		}
	}
	if len(order) != len(units) {
		return nil, ErrDependency
	}
	return order, nil
}

func (p Plan) Encode() ([]byte, error) {
	data, err := json.MarshalIndent(p, "", "  ")
	return append(data, '\n'), err
}

// Check never uses a plan's own hash as authorization. The caller rebuilds
// want from fresh evidence and supplies the separately approved digest.
func (want Plan) Check(data []byte, expected string) error {
	var got Plan
	if artifact.Decode(data, &got) != nil || got.Hash != expected || expected != want.Hash {
		return artifact.ErrInvalid
	}
	h, err := artifact.Hash(got.Contract)
	if err != nil || h != expected {
		return artifact.ErrInvalid
	}
	return nil
}
