package sandbox

import (
	"testing"

	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
)

func TestTriggerMetadataRequired(t *testing.T) {
	c := progctx.Context{Source: progctx.SourceInfo{Trigger: &inventory.TriggerInfo{TableID: "host", Timing: "after", Level: "statement", Events: []string{"insert", "update"}}},
		Relations: []progctx.Relation{{StableID: "host", Name: "Lines", Kind: Table}, {StableID: "audit", Name: "Audit", Kind: Table}}}
	want := TriggerDetails{Table: "Lines", Timing: "after", Level: "row", Kind: Table, Events: []string{"insert", "update"}, Enabled: true}
	deps := []Dependency{{Namespace: "BOX", Name: "Audit"}, {Namespace: "BOX", Name: "Lines"}}
	if !matchesTrigger(c, "BOX", &want, deps) {
		t.Error("row implementation rejected")
	}
	if matchesTrigger(c, "BOX", nil, deps) || matchesTrigger(c, "OTHER", &want, deps) || matchesTrigger(c, "BOX", &want, deps[:1]) {
		t.Error("missing parent binding accepted")
	}
	for _, change := range []func(*TriggerDetails){
		func(x *TriggerDetails) { x.Enabled = false },
		func(x *TriggerDetails) { x.Level = "unknown" },
		func(x *TriggerDetails) { x.Table = "Audit" },
		func(x *TriggerDetails) { x.Timing = "before" },
		func(x *TriggerDetails) { x.Kind = View },
		func(x *TriggerDetails) { x.Events = []string{"insert"} },
	} {
		got := want
		change(&got)
		if matchesTrigger(c, "BOX", &got, deps) {
			t.Error("wrong trigger binding", got)
		}
	}
	c.Source.Trigger.Timing = "instead_of"
	c.Relations[0].Kind = View
	want.Kind, want.Timing = View, "instead_of"
	if !matchesTrigger(c, "BOX", &want, deps) {
		t.Error("view binding rejected")
	}
	want.Level = "statement"
	if matchesTrigger(c, "BOX", &want, deps) {
		t.Error("statement-level INSTEAD OF accepted")
	}
}
