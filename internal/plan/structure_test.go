package plan_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/structure"
)

func related(name string, d structure.Rule) catalog.Object {
	return catalog.Object{Schema: "dbo", Name: name, Parent: "t", Kind: d.Kind, Structure: catalog.Structure{Rule: &d}}
}

func find(t *testing.T, p plan.Plan, name string) plan.Entry {
	t.Helper()
	for _, o := range p.Objects {
		if o.Name == name {
			return o
		}
	}
	t.Fatal("missing object", name)
	return plan.Entry{}
}

func TestStructureNullRuleApproval(t *testing.T) {
	for _, kind := range []string{structure.Index, structure.Unique} {
		t.Run(kind, func(t *testing.T) {
			table := basicTable("t")
			for _, name := range []string{"a", "b"} {
				table.Columns = append(table.Columns, catalog.Column{Ordinal: len(table.Columns) + 1, Name: name, Type: "int", MaxBytes: 4, Precision: 10, Nullable: true})
			}
			d := structure.Rule{Kind: kind, Keys: []structure.Key{{Name: "b"}, {Name: "a"}}, Unique: true, Nulls: structure.NotDistinct, Method: "NONCLUSTERED"}
			var req config.StructureApproval
			buildWith := func(edit func(*config.Config, *profile.Report)) plan.Plan {
				return build(t, []catalog.Object{table, related("uq", d)}, func(c *config.Config, r *profile.Report) {
					if req.ObjectID != "" {
						c.Policy.StructureApprovals = []config.StructureApproval{req}
					}
					if edit != nil {
						edit(c, r)
					}
				})
			}
			original := buildWith(nil)
			o := find(t, original, "uq")
			if original.Executable || !o.BehaviorChanged || o.Decision != plan.OverrideRequired || len(o.Changes) != 1 ||
				o.Changes[0].Action != "accept_nulls" || o.Changes[0].Approved {
				t.Fatal("undisclosed NULL behavior")
			}
			if sql, _ := original.DDL(); len(sql) > 0 {
				t.Fatal("partial DDL before approval")
			}
			req = config.StructureApproval{ObjectID: o.StableID, Action: "accept_nulls", Approval: config.Approval{Ref: "REQ-14"}}
			draft := buildWith(nil)
			req.Hash = find(t, draft, "uq").Changes[0].Hash
			accepted := buildWith(nil)
			sql, err := accepted.DDL()
			if !accepted.Executable || err != nil || !strings.Contains(string(sql), "UNIQUE") || !strings.Contains(string(sql), `("b","a")`) ||
				!find(t, accepted, "uq").Changes[0].Approved {
				t.Fatalf("approved uniqueness %s %v", sql, err)
			}
			if err := accepted.Publish(filepath.Join(t.TempDir(), "out")); err != nil {
				t.Fatal(err)
			}
			if buildWith(func(c *config.Config, r *profile.Report) { c.Target.Namespace = "OTHER" }).Executable ||
				buildWith(func(c *config.Config, r *profile.Report) { delete(r.Evidence.Observations, "integer_structure") }).Executable {
				t.Fatal("approval substituted for profile or target evidence")
			}
			slices.Reverse(d.Keys)
			if buildWith(nil).Executable {
				t.Fatal("changed order retained approval")
			}
			table.Columns[1].Nullable = false
			if q := buildWith(nil); q.Executable || !slices.Contains(q.Blockers, "unmatched_structure_approval") {
				t.Fatal("stale approval accepted")
			}
			req = config.StructureApproval{}
			if q := buildWith(nil); !q.Executable || find(t, q, "uq").BehaviorChanged {
				t.Fatal("partial NULL semantics were not preserved")
			}
			accepted.Tables()[0].Layout.Items[0].Rule.Unique = false
			accepted.PlanHash, _ = accepted.Hash()
			if err := accepted.Publish(filepath.Join(t.TempDir(), "forged")); err == nil {
				t.Fatal("target weakened despite original approval")
			}
		})
	}
}

func TestStructureSpecialIndexes(t *testing.T) {
	for _, tc := range []struct {
		reason string
		edit   func(*catalog.Column, *structure.Rule)
	}{
		{"filtered_index", func(c *catalog.Column, d *structure.Rule) { d.Filter = true; d.Parse("a IS NOT NULL") }},
		{"included_columns", func(c *catalog.Column, d *structure.Rule) { d.Include = []string{"i"} }},
		{"collation_case_accent_or_padding_unverified", func(c *catalog.Column, d *structure.Rule) { c.Type, c.Collation = "char", "Latin1_General_100_CI_AI" }},
		{"collation_case_accent_or_padding_unverified", func(c *catalog.Column, d *structure.Rule) {
			c.Type, c.Collation = "nvarchar", "Latin1_General_100_BIN2"
		}},
		{"expression_index", func(c *catalog.Column, d *structure.Rule) {
			c.Generated = &structure.Rule{Kind: structure.Generated, Column: "a", Precise: true, Deterministic: true}
			c.Generated.Parse("[i]+1")
		}},
		{"disabled_index", func(c *catalog.Column, d *structure.Rule) { d.Disabled = true }},
		{"unsupported_index_semantics", func(c *catalog.Column, d *structure.Rule) { d.IgnoreDuplicate = true }},
		{"unsupported_index_semantics", func(c *catalog.Column, d *structure.Rule) { d.Method = "CLUSTERED COLUMNSTORE" }},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			table := basicTable("t")
			c := catalog.Column{Ordinal: 2, Name: "a", Type: "int", MaxBytes: 4, Precision: 10, Nullable: true}
			d := structure.Rule{Kind: structure.Index, Keys: []structure.Key{{Name: "a"}}, Unique: true, Nulls: structure.NotDistinct, Method: "NONCLUSTERED"}
			tc.edit(&c, &d)
			table.Columns = append(table.Columns, c)
			p := build(t, []catalog.Object{table, related("ix", d)}, nil)
			ix := find(t, p, "ix")
			sql, _ := p.DDL()
			if p.Executable || ix.Decision != plan.Blocked || !slices.Contains(ix.Reasons, tc.reason) || len(sql) > 0 {
				t.Fatalf("unsafe special index %v %s", ix.Reasons, sql)
			}
		})
	}
}

func TestStructureExcludedFunction(t *testing.T) {
	table := basicTable("t")
	fn := catalog.Object{Schema: "dbo", Name: "business", Kind: "sql_scalar_function"}
	p := build(t, []catalog.Object{table, fn}, nil)
	id := find(t, p, "business").StableID
	dep := catalog.Dependency{Kind: "expression", ObjectID: id}
	var objects []catalog.Object
	for _, kind := range []string{structure.Check, structure.Default, structure.Generated} {
		r := structure.Rule{Kind: kind}
		r.Parse("dbo.business([i])")
		if kind == structure.Generated {
			r.Column = "g"
			table.Columns = append(table.Columns, catalog.Column{Ordinal: 2, Name: "g", Type: "int", MaxBytes: 4, Precision: 10, Generated: &r})
			dep.SourceColumn = 2
			table.Dependencies = []catalog.Dependency{dep}
		} else {
			o := related(kind, r)
			o.Dependencies = []catalog.Dependency{dep}
			objects = append(objects, o)
		}
	}
	objects = append(objects, table, fn)
	a := config.Exclusion{ObjectID: id, Reason: "separate deployment", Approval: config.Approval{Ref: "EXC-14"}}
	edit := func(c *config.Config, r *profile.Report) { c.Policy.Exclusions = []config.Exclusion{a} }
	a.Hash = find(t, build(t, objects, edit), "business").Exclusion.Hash
	p = build(t, objects, edit)
	for _, name := range []string{"t", structure.Check, structure.Default} {
		o := find(t, p, name)
		if o.Decision != plan.Blocked || !slices.Contains(o.Reasons, "excluded_dependency") ||
			!slices.ContainsFunc(o.Bindings, func(b plan.Binding) bool { return b.Status == "excluded" && b.ObjectID == id }) {
			t.Fatal("missing precise function dependency", name, o.Reasons, o.Bindings)
		}
	}
	if sql, _ := p.DDL(); p.Executable || len(sql) > 0 {
		t.Fatal("emitted dependent SQL")
	}
}

func TestStructureExplicitIndexConflicts(t *testing.T) {
	table := basicTable("t")
	a := structure.Rule{Kind: structure.Index, Method: "NONCLUSTERED", Keys: []structure.Key{{Name: "i"}}}
	b := a
	check := func() plan.Plan {
		return build(t, []catalog.Object{table, related("first", a), related("second", b)}, nil)
	}
	p := check()
	for _, name := range []string{"first", "second"} {
		if p.Executable || !slices.Contains(find(t, p, name).Reasons, "duplicate_target_index") {
			t.Fatal("missed explicit index conflict", name)
		}
	}
	b.Keys = []structure.Key{{Name: "i", Descending: true}}
	if !check().Executable {
		t.Fatal("distinct key direction was lost")
	}
	b.Keys = a.Keys
	b.Unique, b.Nulls = true, structure.NotDistinct
	if !check().Executable {
		t.Fatal("distinct uniqueness was lost")
	}
}

func TestStructureForeignReferenceDraft(t *testing.T) {
	parent := basicTable("parent")
	parent.Columns = append(parent.Columns, catalog.Column{Ordinal: 2, Name: "tag", Type: "varchar", MaxBytes: 4, Nullable: true})
	child := basicTable("t")
	ref := &structure.Reference{Schema: "dbo", Table: "parent", Columns: []string{"i"}, Match: "SIMPLE", Delete: "CASCADE", Update: "NO ACTION"}
	fk := related("fk", structure.Rule{Kind: structure.Foreign, Keys: []structure.Key{{Name: "i"}}, Reference: ref})
	p := build(t, []catalog.Object{parent, child, fk, basicTable("other")}, nil)
	sql, err := p.DDL()
	if err != nil || p.Executable || strings.Contains(string(sql), "FOREIGN") || strings.Count(string(sql), "CREATE TABLE") != 1 || !strings.Contains(string(sql), `"other"`) {
		t.Fatal("orphan preview", string(sql), err)
	}
	parent.Columns = parent.Columns[:1]
	p = build(t, []catalog.Object{parent, child, fk}, nil)
	sql, err = p.DDL()
	if err != nil || !p.Executable || !strings.Contains(string(sql), `REFERENCES "MIGRATION_TARGET"."parent" ("i") ON DELETE CASCADE`) {
		t.Fatal("unmapped key", string(sql))
	}
	ref.Update = "SET NULL"
	if q := build(t, []catalog.Object{parent, child, fk}, nil); q.Executable || !slices.Contains(find(t, q, "fk").Reasons, "unsupported_reference_column") {
		t.Fatal("set null into a mandatory column")
	}
}
