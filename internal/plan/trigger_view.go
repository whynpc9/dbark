package plan

import (
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
)

// TriggerViewTables accepts only an automatically bound view over fixture
// tables. A view override or an unobserved intermediate view would require
// its own equivalence and execution proof.
func (c Contract) TriggerViewTables(o Entry) ([]Entry, error) {
	v := o.Conversion
	if c.Source.Kind != "sqlserver" || c.Target.Kind != "dm8" || o.Kind != "view" || o.Decision != Auto || o.DefinitionDigest == "" ||
		o.Names == nil || v == nil || !v.Supported || !v.Parsed || !v.Bound || v.OverrideSHA256 != "" || len(v.Dependencies) == 0 ||
		len(v.Columns) != len(o.Columns) || len(o.Names.Columns) != len(o.Columns) || !slices.Contains(c.ViewOrder, o.StableID) {
		return nil, artifact.ErrInvalid
	}
	byID, reviews := c.viewInputs(c.Objects)
	fresh, _ := c.compileView(&o, byID, reviews[o.StableID], nil)
	if !fresh.Supported || fresh.SelectHash != v.SelectHash || fresh.OverrideSHA256 != "" ||
		!slices.Equal(fresh.Columns, v.Columns) || !slices.Equal(fresh.Dependencies, v.Dependencies) {
		return nil, artifact.ErrInvalid
	}
	var deps []Entry
	for _, id := range v.Dependencies {
		if byID[id] == nil {
			return nil, artifact.ErrInvalid
		}
		e := *byID[id]
		if e.Kind != "table" || e.Decision != Auto || e.Names == nil || e.PhysicalName() == "" {
			return nil, artifact.ErrInvalid
		}
		deps = append(deps, e)
	}
	return deps, nil
}

// SandboxTriggerView regenerates the view with the data planner. Rebind
// every input to a quoted, unqualified name in the isolated account. A
// missing mapping must never fall back to the migration namespace.
func (c Contract) SandboxTriggerView(o Entry, namespace string) (string, error) {
	if namespace == "" || namespace == c.Target.Namespace {
		return "", artifact.ErrInvalid
	}
	tables, err := c.TriggerViewTables(o)
	if err != nil {
		return "", err
	}
	names := map[string]string{}
	for _, table := range tables {
		names[table.StableID] = table.PhysicalName()
	}
	query, err := c.ViewSelect(o, names)
	if err != nil {
		return "", err
	}
	return "CREATE VIEW " + quote(namespace) + "." + quote(o.PhysicalName()) + " " + o.ViewColumns() + " AS " + query, nil
}
