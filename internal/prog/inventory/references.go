package inventory

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
)

// reference is one name as the catalog or the text wrote it, without quotes.
// Empty inner parts are defaults, as in db..name.
type reference struct {
	parts   []string
	id      int
	class   string
	use     string
	caller  bool
	catalog bool
}

type names struct {
	source catalog.Source
	fold   bool
	byID   map[int]catalog.Key
	byName map[string][]catalog.Key
	types  map[string]catalog.Key
}

func (n names) key(schema, name string) string {
	if n.fold {
		schema, name = strings.ToLower(schema), strings.ToLower(name)
	}
	return schema + "\x00" + name
}

func (n *names) same(a, b string) bool { return a == b || n.fold && strings.EqualFold(a, b) }

func (n *names) add(id int, k catalog.Key) {
	if id == 0 {
		n.types[n.key(k.Schema, k.Name)] = k
		return
	}
	n.byID[id] = k
	n.byName[n.key(k.Schema, k.Name)] = append(n.byName[n.key(k.Schema, k.Name)], k)
}

// Microsoft resolves names with these prefixes in the system catalog first.
func systemName(schema, name string) bool {
	schema, name = strings.ToLower(schema), strings.ToLower(name)
	return schema == "sys" || schema == "information_schema" || (schema == "" || schema == "dbo") && (strings.HasPrefix(name, "sp_") || strings.HasPrefix(name, "xp_"))
}

func (n *names) resolve(ref reference, from Object) Dependency {
	d := Dependency{Kind: "unknown", State: Missing, Uses: []string{}, Catalog: ref.catalog, Parsed: !ref.catalog}
	if ref.use != "" {
		d.Uses = []string{ref.use}
	}
	p := ref.parts
	if len(p) == 0 {
		d.Name, d.State = "<unresolved>", External
		return d
	}
	d.Name = p[len(p)-1]
	if len(p) > 1 {
		d.Schema = p[len(p)-2]
	}
	if len(p) > 2 {
		d.Database = p[len(p)-3]
	}
	if len(p) > 3 {
		d.Server = p[len(p)-4]
	}
	if d.Server != "" || len(p) > 4 {
		d.State = External
		return d
	}
	if d.Database != "" && !n.same(d.Database, n.source.Database) {
		d.State = External
		return d
	}
	d.Database = ""
	bind := func(k catalog.Key) Dependency {
		d.Schema, d.Name, d.Kind, d.State, d.StableID = k.Schema, k.Name, k.Kind, Resolved, k.ID(n.source)
		return d
	}
	if k, ok := n.byID[ref.id]; ok {
		return bind(k)
	}
	find := n.local
	if ref.class == "type" || ref.use == "type" {
		find = n.userType
	}
	if d.Schema != "" {
		if k, ok := find(d.Schema, d.Name); ok {
			return bind(k)
		}
	} else {
		// The module's own schema comes first, then dbo. EXEC uses the
		// caller's schema, so two candidates leave the binding open.
		own, a := find(from.Schema, d.Name)
		dbo, b := find("dbo", d.Name)
		switch {
		case a && b && own != dbo:
			d.State = Ambiguous
			return d
		case a:
			return bind(own)
		case b:
			return bind(dbo)
		}
	}
	if systemName(d.Schema, d.Name) {
		d.State, d.Kind = System, "system"
	}
	return d
}

func (n *names) local(schema, name string) (catalog.Key, bool) {
	list := n.byName[n.key(schema, name)]
	if len(list) != 1 {
		return catalog.Key{}, false
	}
	return list[0], true
}

func (n *names) userType(schema, name string) (catalog.Key, bool) {
	k, ok := n.types[n.key(schema, name)]
	return k, ok
}

// merge joins both views of the same object and keeps track of who saw it.
func (o *Object) merge(d Dependency) {
	for i, have := range o.Dependencies {
		same := d.StableID != "" && d.StableID == have.StableID ||
			d.StableID == "" && have.StableID == "" && d.State == have.State && strings.EqualFold(d.Name, have.Name) &&
				strings.EqualFold(d.Schema, have.Schema) && strings.EqualFold(d.Database, have.Database) && strings.EqualFold(d.Server, have.Server)
		if same {
			have.Catalog, have.Parsed = have.Catalog || d.Catalog, have.Parsed || d.Parsed
			for _, use := range d.Uses {
				if !slices.Contains(have.Uses, use) {
					have.Uses = append(have.Uses, use)
				}
			}
			slices.Sort(have.Uses)
			o.Dependencies[i] = have
			return
		}
	}
	o.Dependencies = append(o.Dependencies, d)
}

// parsed lists the named objects of an outline. Local names such as CTEs,
// temporary tables and the trigger's own rows are not dependencies.
func parsed(o *outline.Outline) []reference {
	var out []reference
	for _, a := range o.Accesses {
		if a.Kind == "relation" && a.Mode != "ddl" {
			out = append(out, reference{parts: a.Name, use: a.Mode})
		}
	}
	for _, c := range o.Calls {
		if c.Resolution == outline.Builtin || c.Kind == "method" || len(c.Name) == 0 {
			continue
		}
		out = append(out, reference{parts: c.Name, use: "execute"})
	}
	return out
}
