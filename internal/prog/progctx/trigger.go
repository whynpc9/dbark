package progctx

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

// trigger has the complete set of explicitly referenced tables. Add the
// host even when the SQL Server expression catalog omits the ON edge.
func (c *Context) trigger(in Input) {
	o := in.Object
	if in.Inventory.Source.Kind != "sqlserver" || in.Plan.Target.Kind != "dm8" {
		c.block("trigger_route_not_supported", o.QualifiedName)
		return
	}
	for _, why := range in.Inventory.TriggerBlockers(o) {
		c.block(why, o.QualifiedName)
	}
	parent, ok := in.Inventory.TriggerParent(o)
	if !ok {
		return
	}
	required := []string{"prog_language", "prog_statement_triggers", "prog_trigger_nesting", "prog_trigger_recursion", "prog_exception_model", "prog_object_recheck", "prog_object_status"}
	if parent.Kind == "view" {
		required = append(required, "prog_instead_of_triggers")
		c.triggerView(in, parent)
	}
	for _, key := range required {
		if !in.Profile.Tested(key) {
			c.block("trigger_capability_not_proven", key)
		}
	}
	for _, rel := range c.Relations {
		if rel.StableID != parent.StableID {
			continue
		}
		tr := o.Trigger
		when := strings.ToUpper(strings.ReplaceAll(tr.Timing, "_", " "))
		level := "ROW"
		if q, err := o.Outline(in.Inventory.Source, in.SourceText); tr.Timing == "after" && err == nil && !slices.ContainsFunc(q.Accesses, func(a outline.Access) bool { return a.Kind == "transition_table" }) {
			level = "STATEMENT"
		}
		c.Target.Header = "CREATE TRIGGER " + c.Target.Quoted + " " + when + " " + strings.ToUpper(strings.Join(tr.Events, " OR ")) + " ON " + rel.Quoted + " FOR EACH " + level
		return
	}
	c.block("trigger_parent_not_approved", o.QualifiedName)
}

func (c *Context) triggerView(in Input, parent inventory.Dependency) {
	view, ok := entry(in.Plan, parent.StableID)
	tables, err := in.Plan.TriggerViewTables(view)
	if !ok || err != nil {
		c.block("trigger_view_not_approved", parent.Name)
		return
	}
	for _, t := range tables {
		if !slices.ContainsFunc(c.Relations, func(r Relation) bool { return r.StableID == t.StableID }) {
			c.relation(in, inventory.Dependency{StableID: t.StableID, Name: t.Name, Schema: t.Schema, Kind: "table", Uses: []string{"view_input"}})
		}
	}
	r := Relation{StableID: parent.StableID, Source: view.QualifiedName, Kind: "view", Name: view.PhysicalName(), Quoted: quote(view.PhysicalName()), Uses: []string{"trigger_on"}, PrimaryKey: []string{}}
	for i, col := range view.Columns {
		target := view.Conversion.Columns[i]
		r.Columns = append(r.Columns, Argument{Source: col.Name, Name: target.Name, SourceType: declared(col), Type: target.Type, Nullable: col.Nullable})
	}
	c.Relations = append(c.Relations, r)
}
