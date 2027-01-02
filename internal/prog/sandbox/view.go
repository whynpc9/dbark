package sandbox

import (
	"context"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/progctx"
)

// ViewSpec is a closed, planner-generated view over local fixture tables.
// The DDL must contain the complete quoted output column list. Columns
// carries physical declarations, not source names or agent-provided SQL.
type ViewSpec struct {
	TableSpec
	Columns []catalog.Column
	Tables  []string
}

// ViewInspector verifies identity, projection and the exact underlying
// tables. Pin the returned fingerprint immediately after executing the
// planned DDL and recheck it before every use. DM8 rewrites view text.
type ViewInspector interface {
	ViewFingerprint(context.Context, Physical, ViewSpec) (string, error)
}

func TriggerView(c plan.Contract, o plan.Entry, namespace string) (ViewSpec, error) {
	ddl, err := c.SandboxTriggerView(o, namespace)
	if err != nil {
		return ViewSpec{}, err
	}
	spec := ViewSpec{TableSpec: TableSpec{StableID: o.StableID, Name: o.PhysicalName(), DDL: ddl}, Columns: o.Physical().Columns}
	tables, err := c.TriggerViewTables(o)
	if err != nil {
		return ViewSpec{}, err
	}
	for _, table := range tables {
		spec.Tables = append(spec.Tables, table.PhysicalName())
	}
	return spec, nil
}

// Each view must be the one the context binds and every underlying table
// must be a local fixture. A view cannot impersonate a table or routine.
func validViews(j Job, transitive bool) bool {
	views := map[string]string{}
	add := func(c progctx.Context) bool {
		for _, r := range c.Relations {
			if r.Kind == View {
				if name, ok := views[r.StableID]; ok && name != r.Name {
					return false
				}
				views[r.StableID] = r.Name
			}
		}
		return true
	}
	if !add(j.Context) {
		return false
	}
	// Compile needs direct fixtures. Verify also receives the complete
	// dependency closure, including any nested views.
	if transitive {
		for _, r := range j.Routines {
			if !add(r.Context) {
				return false
			}
		}
	}
	if len(views) != len(j.Views) {
		return false
	}
	for _, v := range j.Views {
		if v.Name == "" || v.StableID == "" || len(v.Columns) == 0 || len(v.Tables) == 0 || views[v.StableID] != v.Name ||
			v.Name == j.Context.Target.Name || v.StableID == j.Context.StableID ||
			slices.ContainsFunc(j.Routines, func(r RoutineSpec) bool { return r.Name == v.Name || r.StableID == v.StableID }) ||
			slices.ContainsFunc(j.Tables, func(t TableSpec) bool { return t.Name == v.Name || t.StableID == v.StableID }) {
			return false
		}
		delete(views, v.StableID)
		for _, name := range v.Tables {
			if !slices.ContainsFunc(j.Tables, func(t TableSpec) bool { return t.Name == name }) {
				return false
			}
		}
	}
	return true
}

func (g *Registry) verifyView(ctx context.Context, t Target, p Physical, v ViewSpec) error {
	r := g.Objects[v.StableID]
	reader, ok := t.(ViewInspector)
	if !ok || !r.confirmed() || p.Kind != View || !p.Valid || p.ID != r.PhysicalID || p.Name != v.Name ||
		r.SQLSHA256 != artifact.SHA256([]byte(v.DDL)) {
		return ErrNotCompiled
	}
	hash, err := reader.ViewFingerprint(ctx, p, v)
	if err != nil {
		return err
	}
	if hash != r.ViewFingerprint {
		return ErrNotCompiled
	}
	return nil
}
