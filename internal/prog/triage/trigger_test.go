package triage

import (
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

func TestTriggerDependencyOrder(t *testing.T) {
	table := func(name string) string { return (catalog.Key{Schema: "dbo", Name: name, Kind: "table"}).ID(source) }
	trigger := func(name, parent, write string) inventory.Object {
		return object(name, inventory.Trigger, func(o *inventory.Object) {
			o.Parent = parent
			o.Trigger = &inventory.TriggerInfo{TransitionRules: catalog.TriggerTransition, TableID: table(parent), Level: "statement", Timing: "after", Events: []string{"insert"}}
		}, depends(inventory.Dependency{Schema: "dbo", Name: write, Kind: "table", StableID: table(write), State: inventory.Resolved, Catalog: true, Parsed: true, Uses: []string{"write"}}))
	}
	a, b := trigger("a", "A", "B"), trigger("b", "B", "C")
	graph, inv := build(t, Exclusions{}, a, b)
	item, _ := graph.Find(a.StableID)
	if item.Order != 1 || !slices.Equal(item.Needs, []string{b.StableID}) || len(item.Disagreements) != 0 {
		t.Error("missing firing edge")
	}
	if !slices.Contains(inv.TriggerBlockers(a), "trigger_nesting_disabled") {
		t.Error("nesting disabled")
	}
	inv.Environment.NestedTriggers = true
	if got := inv.TriggerBlockers(a); len(got) > 0 {
		t.Error(got)
	}
	if _, ok := inv.TriggerParent(b); !ok {
		t.Fatal("host id rejected")
	}
	wrong := b
	wrong.Parent = "A"
	if _, ok := inv.TriggerParent(wrong); ok {
		t.Error("accepted another host")
	}
	for _, change := range []func(*inventory.TriggerInfo){
		func(x *inventory.TriggerInfo) { x.NotForReplication = true },
		func(x *inventory.TriggerInfo) { x.Order = []string{"first:insert"} },
		func(x *inventory.TriggerInfo) { x.Disabled = true },
		func(x *inventory.TriggerInfo) { x.Level = "row" },
		func(x *inventory.TriggerInfo) { x.Timing = "instead_of" },
		func(x *inventory.TriggerInfo) { x.Events = []string{"merge"} },
		func(x *inventory.TriggerInfo) { x.Events = []string{"delete", "delete"} },
	} {
		x, info := b, *b.Trigger
		x.Trigger = &info
		change(&info)
		if len(inv.TriggerBlockers(x)) == 0 {
			t.Error("unsafe activation accepted")
		}
	}
	c := trigger("c", "C", "A")
	cycle, _ := build(t, Exclusions{}, a, b, c)
	for _, node := range cycle.Items {
		if node.Order >= 0 || node.Verdict == Eligible {
			t.Error("implicit trigger cycle scheduled", node)
		}
	}
	other := trigger("other", "A", "D")
	_, cofire := build(t, Exclusions{}, a, other)
	if !slices.Contains(cofire.TriggerBlockers(a), "trigger_order_not_proven") {
		t.Error("sibling trigger ignored")
	}
}
