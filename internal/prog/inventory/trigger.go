package inventory

import (
	"slices"

	"github.com/whynpc9/dbark/internal/catalog"
)

// TriggerParent checks the parent id in the database where it was read.
// SQL Server scopes a DML trigger and its parent to the same schema. The
// ON clause is not necessarily in sys.sql_expression_dependencies.
func (i Inventory) TriggerParent(o Object) (Dependency, bool) {
	if i.Source.Kind == "sqlserver" && o.Kind == Trigger && o.Trigger != nil && o.Parent != "" && o.Schema != "" {
		for _, kind := range []string{"table", "view"} {
			key := catalog.Key{Schema: o.Schema, Name: o.Parent, Kind: kind}
			if key.ID(i.Source) == o.Trigger.TableID {
				return Dependency{StableID: o.Trigger.TableID, Schema: o.Schema, Name: o.Parent, Kind: kind, State: Resolved, Uses: []string{"trigger_on"}}, true
			}
		}
	}
	return Dependency{}, false
}

// RuntimeDependencies adds the objects needed to fire a DML trigger to the
// explicit references of its body. These edges are derived, not claims
// about what the expression catalog or the statement outline recorded.
// Include every active trigger on a written relation. An unchanged server
// setting alone cannot prove that a particular event is unreachable.
func (i Inventory) RuntimeDependencies(o Object) []Dependency {
	parent, ok := i.TriggerParent(o)
	if !ok {
		return o.Dependencies
	}
	deps := slices.Clone(o.Dependencies)
	written := map[string]bool{}
	present := false
	for n, d := range deps {
		if slices.Contains(d.Uses, "write") {
			written[d.StableID] = true
		}
		if d.StableID == parent.StableID {
			present = true
			deps[n].Uses = append(slices.Clone(d.Uses), "trigger_on")
			slices.Sort(deps[n].Uses)
		}
	}
	if !present {
		deps = append(deps, parent)
	}
	for _, other := range i.Objects {
		if other.StableID == o.StableID || other.Kind != Trigger || other.Trigger == nil || other.Trigger.Disabled ||
			!written[other.Trigger.TableID] {
			continue
		}
		deps = append(deps, Dependency{StableID: other.StableID, Schema: other.Schema, Name: other.Name, Kind: other.NativeKind, State: Resolved, Uses: []string{"fires_trigger"}})
	}
	return deps
}

// TriggerBlockers lists settings the SQL Server to DM8 route cannot
// reproduce. DM8 has no INSTEAD OF trigger on a table. Its nested and
// recursive triggers always fire. Never silently change either server.
func (i Inventory) TriggerBlockers(o Object) []string {
	parent, ok := i.TriggerParent(o)
	if !ok {
		return []string{"trigger_parent_unknown"}
	}
	var reasons []string
	tr := o.Trigger
	if tr.TransitionRules != catalog.TriggerTransition {
		reasons = append(reasons, "trigger_transition_rules_changed")
	}
	if tr.Disabled || tr.NotForReplication || len(tr.Order) != 0 {
		reasons = append(reasons, "trigger_activation_not_supported")
	}
	if tr.Level != "statement" || len(tr.Events) == 0 || slices.ContainsFunc(tr.Events, func(s string) bool {
		return s != "insert" && s != "delete" && s != "update"
	}) || len(slices.Compact(slices.Clone(tr.Events))) != len(tr.Events) || !slices.IsSorted(tr.Events) {
		reasons = append(reasons, "trigger_events_invalid")
	}
	if parent.Kind == "table" && tr.Timing != "after" || parent.Kind == "view" && tr.Timing != "instead_of" {
		reasons = append(reasons, "trigger_timing_not_supported")
	}
	if slices.ContainsFunc(i.Objects, func(other Object) bool {
		return other.Kind == Trigger && other.Trigger != nil && other.StableID != o.StableID && !other.Trigger.Disabled && other.Trigger.TableID == tr.TableID
	}) {
		reasons = append(reasons, "trigger_order_not_proven")
	}
	for _, d := range i.RuntimeDependencies(o) {
		if d.StableID == tr.TableID && slices.Contains(d.Uses, "write") && (!i.Environment.RecursiveTriggers || !i.Environment.NestedTriggers) {
			reasons = append(reasons, "trigger_recursion_disabled")
		}
		if slices.Contains(d.Uses, "fires_trigger") && !i.Environment.NestedTriggers {
			reasons = append(reasons, "trigger_nesting_disabled")
		}
	}
	return reasons
}
