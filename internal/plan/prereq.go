package plan

import (
	"fmt"
	"maps"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/bundle"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
	"github.com/whynpc9/dbark/internal/structure"
)

const scalarFunction = "sql_scalar_function"
const prerequisite = "prerequisite"

type callSite struct {
	caller string
	edge   catalog.Dependency
}

func (c Contract) scalarID(schema, name string) string {
	return catalog.Key{Schema: schema, Kind: scalarFunction, Name: name}.ID(c.Source)
}

// A call is a use only if its spelling, caller (including computed column)
// and an independently resolved catalog edge all identify the same routine.
// Unsupported SQL, an excluded parent and a manual rewrite cannot add uses.
func (c Contract) calls(entries []Entry) map[callSite]int {
	if c.FormatVersion != PrereqVersion {
		return nil
	}
	tables := map[[2]string]bool{}
	for _, o := range entries {
		if o.Kind == "table" && o.Decision != Excluded {
			tables[[2]string{o.Schema, o.Name}] = true
		}
	}
	// A copied value does not need a runtime function on the target.
	// Its recorded source dependency must not grant a deployment slot.
	materialized := map[slot]bool{}
	for _, a := range c.Policy.StructureApprovals {
		if a.Action == "materialize" {
			materialized[slot{a.ObjectID, a.Column}] = true
		}
	}
	out := map[callSite]int{}
	for _, o := range entries {
		if o.Decision == Excluded || !o.HasCalls() {
			continue
		}
		deps := make(map[catalog.Dependency]bool, len(o.Dependencies))
		for _, d := range o.Dependencies {
			deps[d] = true
		}
		add := func(column int, schema, name string, arity int) {
			edge := catalog.Dependency{Kind: "expression", ObjectID: c.scalarID(schema, name), SourceColumn: column}
			if !deps[edge] {
				return
			}
			k := callSite{o.StableID, edge}
			if n, ok := out[k]; ok && n != arity {
				arity = -1
			}
			out[k] = arity
		}
		rule := func(col int, r *structure.Rule) {
			if r == nil || r.Rejected != "" {
				return
			}
			for _, f := range r.Expression.Calls() {
				add(col, f.Schema, f.Name, len(f.Args))
			}
		}
		switch o.Kind {
		case structure.Check, structure.Default:
			if tables[[2]string{o.Schema, o.Parent}] && o.Rule != nil && o.Rule.Kind == o.Kind {
				rule(0, o.Rule)
			}
		case "table":
			for _, col := range o.Columns {
				if col.Generated != nil && col.Generated.Kind == structure.Generated && col.Generated.Column == col.Name && !materialized[slot{o.StableID, col.Ordinal}] {
					rule(col.Ordinal, col.Generated)
				}
			}
		case "view":
			if o.View == nil || o.View.Grammar != sqlsyntax.CallGrammar || o.DefinitionDigest == "" {
				continue
			}
			if q := o.View.Query(sqlsyntax.SQLServer); q != nil {
				for _, f := range q.Calls() {
					add(0, f.Name[0].Text, f.Name[1].Text, len(f.Args))
				}
			}
		}
	}
	return out
}

// PrerequisiteIDs is the exact transitive closure. A function reading a
// table cannot be deployed before that table exists.
func (c Contract) PrerequisiteIDs() ([]string, error) {
	if c.FormatVersion != PrereqVersion || c.Source.Kind != "sqlserver" || c.Target.Kind != "dm8" ||
		!c.InventoryComplete || c.Verification.Level != "full" || c.Scope == nil {
		return nil, artifact.ErrInvalid
	}
	byID := map[string]Entry{}
	for _, o := range c.Objects {
		byID[o.StableID] = o
	}
	var todo []string
	for k, n := range c.calls(c.Objects) {
		if n < 0 {
			return nil, bundle.ErrDependency
		}
		todo = append(todo, k.edge.ObjectID)
	}
	seen := map[string]bool{}
	for len(todo) > 0 {
		id := todo[0]
		todo = todo[1:]
		if seen[id] {
			continue
		}
		o, ok := byID[id]
		if !ok || o.Kind != scalarFunction || o.Key().ID(c.Source) != id || o.DefinitionDigest == "" ||
			o.Decision != Excluded || o.Exclusion == nil || !o.Exclusion.Approved || o.Names == nil {
			return nil, bundle.ErrDependency
		}
		seen[id] = true
		for _, d := range o.Dependencies {
			if d != (catalog.Dependency{Kind: "expression", ObjectID: d.ObjectID}) || d.ObjectID == id {
				return nil, bundle.ErrDependency
			}
			todo = append(todo, d.ObjectID)
		}
	}
	if len(seen) == 0 {
		return nil, bundle.ErrDependency
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// Validate names again for excluded functions, including both collision
// passes suppressed by the data-only exclusion.
func (c Contract) CheckPrerequisites(p bundle.Prerequisites) error {
	ids, err := c.PrerequisiteIDs()
	if err != nil || !p.Valid() || p.Namespace != c.Target.Namespace || p.ProfileHash != c.Target.ProfileID ||
		len(p.Units) != len(ids) {
		return artifact.ErrInvalid
	}
	prefix := map[string]string{}
	for _, m := range c.Scope.Schemas {
		prefix[m.Source] = m.Prefix
	}
	for i, id := range ids {
		if p.Units[i].StableID != id {
			return artifact.ErrInvalid
		}
	}
	before, after := map[string]bool{}, map[string]bool{}
	for _, o := range c.Objects {
		u, in := p.Find(o.StableID)
		if in {
			if u.Name != o.PhysicalName() || len(u.Needs) != len(o.Dependencies) {
				return artifact.ErrInvalid
			}
			for _, d := range o.Dependencies {
				if !slices.Contains(u.Needs, d.ObjectID) {
					return bundle.ErrDependency
				}
			}
		} else if o.Decision == Excluded {
			continue
		}
		raw := fold(prefix[o.Schema] + o.Name)
		key, bad := DM8ProgramKey(o.PhysicalName())
		if in && (bad != nil || !validSpelling(prefix[o.Schema]+o.Name)) {
			return artifact.ErrInvalid
		}
		if bad != nil {
			key = fold(o.PhysicalName())
		}
		// Ordinary data-only collisions retain their own plan blockers.
		priorRaw, seenRaw := before[raw]
		priorKey, seenKey := after[key]
		if priorRaw || priorKey || in && (seenRaw || seenKey) {
			return artifact.ErrInvalid
		}
		before[raw], after[key] = in, in
	}
	for k, n := range c.calls(c.Objects) {
		u, ok := p.Find(k.edge.ObjectID)
		if !ok || u.Arity != n {
			return bundle.ErrDependency
		}
	}
	return nil
}

// A declaration can satisfy one caller while leaving another blocked.
// Keep the missing edge on the caller that requires the extra modifier.
func (c Contract) bindFunction(o, dst *Entry, b *Binding, calls map[callSite]int) {
	n, ok := calls[callSite{o.StableID, b.Dependency}]
	if !ok || n < 0 {
		b.Status = "unmatched_function"
		return
	}
	b.Status, b.Target = "missing_prerequisite", dst.TargetName
	if c.Prerequisites == nil || dst.Decision != Excluded || dst.Exclusion == nil || !dst.Exclusion.Approved {
		return
	}
	u, found := c.Prerequisites.Find(b.ObjectID)
	if !found || u.Arity != n || u.Name != dst.PhysicalName() {
		return
	}
	switch {
	case o.Kind == structure.Default && !u.ForCalculate:
		o.refuse("dm8_default_requires_for_calculate")
	case o.Kind == "table" && b.SourceColumn != 0 && !u.Deterministic:
		o.refuse(fmt.Sprintf("column_%d_function_not_deterministic", b.SourceColumn))
	default:
		b.Status = prerequisite
	}
}

func (c Contract) function(caller *Entry, column int, schema, name string, arity int) (bundle.Function, bool) {
	if c.Prerequisites == nil {
		return bundle.Function{}, false
	}
	id := c.scalarID(schema, name)
	edge := catalog.Dependency{Kind: "expression", ObjectID: id, SourceColumn: column}
	u, ok := c.Prerequisites.Find(id)
	return u, ok && u.Arity == arity && slices.ContainsFunc(caller.Bindings, func(b Binding) bool {
		return b.Dependency == edge && b.Status == prerequisite && b.Target == quote(c.Target.Namespace)+"."+quote(u.Name)
	})
}
