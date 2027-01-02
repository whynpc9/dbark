package deploy

import (
	"slices"

	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

// Check the source host and the complete physical observation scope
// independently of the signed program's target name. The caller has
// revalidated the executable data plan, including its original approvals.
func triggerUnit(u Unit, p plan.Plan, entries map[string]plan.Entry, units map[string]Unit) bool {
	tr := u.Trigger
	if !tr.Valid() || tr.FunctionID != "" || tr.Level != "statement" || !slices.IsSorted(tr.Events) ||
		u.Conditions.Mode != disposition.Tested || len(u.Conditions.Differences) > 0 ||
		!p.TriggerDeferred(u.StableID, tr.TableID) {
		return false
	}
	parent, ok := entries[tr.TableID]
	if !ok || parent.Decision != plan.Auto || parent.Names == nil ||
		!(parent.Kind == "table" && tr.Timing == "after" || parent.Kind == "view" && tr.Timing == "instead_of") {
		return false
	}
	want := map[string]bool{}
	for _, b := range entries[u.StableID].Bindings {
		if b.Status == "trigger_local" {
			continue
		}
		o, ok := entries[b.ObjectID]
		if !ok || b.Status != "mapped" || o.Decision != plan.Auto {
			return false
		}
		switch o.Kind {
		case "table":
			want[o.StableID] = true
		case "view":
			if o.StableID != parent.StableID {
				return false
			}
			tables, err := p.TriggerViewTables(o)
			if err != nil {
				return false
			}
			for _, t := range tables {
				want[t.StableID] = true
			}
		default:
			return false
		}
	}
	for _, id := range u.Needs {
		next, ok := units[id]
		if !ok || next.Kind != inventory.Trigger || next.Trigger == nil {
			return false
		}
		for _, table := range next.Trigger.Tables {
			want[table] = true
		}
	}
	return len(want) == len(tr.Tables) && !slices.ContainsFunc(tr.Tables, func(id string) bool { return !want[id] })
}
