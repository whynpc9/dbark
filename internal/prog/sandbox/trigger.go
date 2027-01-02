package sandbox

import (
	"slices"

	"github.com/whynpc9/dbark/internal/prog/progctx"
)

const (
	Trigger = "trigger"
	View    = "view"
)

// TriggerDetails describes an enabled or disabled trigger on a relation
// in the current namespace. Valid compilation alone says nothing about
// activation, timing or which events reach the body.
type TriggerDetails struct {
	Table   string   `json:"table"`
	Kind    string   `json:"relation_kind"`
	Timing  string   `json:"timing"`
	Level   string   `json:"level"`
	Events  []string `json:"events"`
	Enabled bool     `json:"enabled"`
}

func matchesTrigger(c progctx.Context, namespace string, tr *TriggerDetails, deps []Dependency) bool {
	want := c.Source.Trigger
	if tr == nil || want == nil || !tr.Enabled || want.Disabled || tr.Timing != want.Timing ||
		len(tr.Events) == 0 || !slices.Equal(tr.Events, want.Events) || tr.Level != "row" && tr.Level != "statement" {
		return false
	}
	switch tr.Timing {
	case "instead_of":
		if tr.Level != "row" || tr.Kind != View {
			return false
		}
	case "after":
		if tr.Kind != Table {
			return false
		}
	default:
		return false
	}
	return slices.ContainsFunc(c.Relations, func(r progctx.Relation) bool {
		return r.StableID == want.TableID && r.Kind == tr.Kind && r.Name == tr.Table
	}) && slices.Contains(deps, Dependency{Namespace: namespace, Name: tr.Table})
}
