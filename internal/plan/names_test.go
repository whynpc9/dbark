package plan_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

func TestNameRulesAndCollisionBoundaries(t *testing.T) {
	long := strings.Repeat("表", 43)
	const tableSuffix = "_1f804703f7d491b9"
	keep := strings.Repeat("表", 37) + tableSuffix
	o := basicTable(long)
	o.Columns[0].Name = strings.Repeat("列", 43)
	o.PrimaryKey = []string{o.Columns[0].Name}
	o.Columns = append(o.Columns, catalog.Column{Ordinal: 4, Name: `select"x`, Type: "tinyint"})
	p := build(t, []catalog.Object{o}, nil)
	entry := p.Objects[0]
	dst := entry.Physical()
	if !p.Executable || entry.Name != long || !entry.Names.Shortened || dst.Name != keep ||
		dst.Columns[0].Name != strings.Repeat("列", 37)+"_3f22b29ceaaa824f" || dst.PrimaryKey[0] != dst.Columns[0].Name ||
		entry.Columns[0].Name != o.PrimaryKey[0] || !utf8.ValidString(dst.Name) || len(dst.Name) != 128 {
		t.Fatal("wrong physical projection")
	}
	ddl, err := p.DDL()
	if err != nil || !strings.Contains(string(ddl), `"select""x" SMALLINT CHECK ("select""x" BETWEEN 0 AND 255)`) ||
		!strings.Contains(string(ddl), `PRIMARY KEY ("`+dst.PrimaryKey[0]+`")`) {
		t.Fatal("name mismatch", err)
	}
	for _, pair := range [][2]string{{"Case", "case"}, {"e\u0301", "é"}, {"Ａ", "A"}, {"Straße", "STRASSE"}, {long, keep}} {
		q := build(t, []catalog.Object{basicTable(pair[0]), basicTable(pair[1])}, nil)
		sql, err := q.DDL()
		if q.Executable || err != nil || len(sql) != 0 {
			t.Fatal("conflict reached DDL", pair)
		}
		for _, e := range q.Objects {
			if e.Decision != plan.Blocked || !slices.Contains(e.Reasons, "name_collision") {
				t.Fatal("asymmetric refusal")
			}
		}
		col := basicTable("t")
		col.PrimaryKey = []string{pair[0]}
		col.Columns = []catalog.Column{{Name: pair[0], Ordinal: 1, Type: "int"}, {Name: pair[1], Ordinal: 2, Type: "int"}}
		q = build(t, []catalog.Object{col}, nil)
		if q.Executable || !slices.Contains(q.Objects[0].Reasons, "column_name_collision") {
			t.Fatal("duplicate destination columns")
		}
	}
	for _, name := range []string{"ROWID", "TrxId", "versions_operation", "versions_endtime", "versions_starttrxid", "versions_starttime", "versions_endtrxid"} {
		bad := basicTable("t")
		bad.PrimaryKey[0], bad.Columns[0].Name = name, name
		if q := build(t, []catalog.Object{bad}, nil); q.Executable {
			t.Errorf("forbidden column %s", name)
		}
	}
	for _, name := range []string{"foo$AUX", "foo$rot", "ＤＤＬ_STEPS", "migration_JOBS", " table", "table ", long + "\tx"} {
		if q := build(t, []catalog.Object{basicTable(name)}, nil); q.Executable {
			t.Errorf("reserved or unsafe name %s", name)
		}
	}
	for _, namespace := range []string{"sYsDbA", "SYS", "user@", "user ", long} {
		q := build(t, []catalog.Object{basicTable("t")}, func(c *config.Config, _ *profile.Report) { c.Target.Namespace = namespace })
		if q.Executable || !slices.Contains(q.Objects[0].Reasons, "target_identifier") {
			t.Errorf("unsafe target namespace %s", namespace)
		}
	}
	objects := []catalog.Object{o, basicTable(long + "b"), basicTable("SELECT"), basicTable(strings.Repeat("😀", 32))}
	q := build(t, objects, nil)
	slices.Reverse(objects)
	r := build(t, objects, nil)
	if !q.Executable || q.PlanHash != r.PlanHash || q.DDLSHA256 != r.DDLSHA256 {
		t.Fatal("discovery order changed name allocation")
	}
	for _, e := range r.Objects {
		if e.Name != long && e.Name != long+"b" && e.PhysicalName() != e.Name {
			t.Fatal("shortened a valid name")
		}
	}
	r.Objects[0].Names.Name = "replaced"
	r.PlanHash, _ = r.Hash()
	if r.Publish(filepath.Join(t.TempDir(), "edited")) == nil {
		t.Fatal("accepted a self-hashed substitute name")
	}
}

func TestSchemaPrefixRequiresAnExplicitCurrentApproval(t *testing.T) {
	a, b := basicTable("orders"), basicTable("orders")
	b.Schema = "sales"
	objects := []catalog.Object{a, b}
	missing := build(t, objects[:1], func(c *config.Config, _ *profile.Report) { c.Target.SchemaMappings = nil })
	if missing.Executable || !slices.Contains(missing.Blockers, "schema_mapping_required") {
		t.Fatal("dbo mapped implicitly")
	}
	var hash string
	makePlan := func(edit func(*config.Config)) plan.Plan {
		return build(t, objects, func(c *config.Config, _ *profile.Report) {
			c.Source.Schemas = []string{"sales", "dbo"}
			c.Target.SchemaMappings = []config.SchemaMapping{{Source: "sales", Prefix: "s_"}, {Source: "dbo", Prefix: "d_"}}
			c.Policy.PrefixApproval = &config.Approval{Ref: "MAP-13", Hash: hash}
			if edit != nil {
				edit(c)
			}
		})
	}
	draft := makePlan(nil)
	if draft.Executable || draft.Scope.Prefix.Approved || !slices.Contains(draft.Blockers, "prefix_approval_required") {
		t.Fatal("unapproved merge")
	}
	hash = draft.Scope.Prefix.Hash
	p := makePlan(nil)
	q := makePlan(func(c *config.Config) { slices.Reverse(c.Source.Schemas); slices.Reverse(c.Target.SchemaMappings) })
	if !p.Executable || p.PlanHash == draft.PlanHash || q.PlanHash != p.PlanHash || p.Objects[0].TargetName == p.Objects[1].TargetName {
		t.Fatal("unstable prefix mapping")
	}
	for _, edit := range []func(*config.Config){
		func(c *config.Config) { c.Target.SchemaMappings[0].Prefix = "d_" },
		func(c *config.Config) { c.Target.SchemaMappings[0].Prefix = "D_" },
		func(c *config.Config) { c.Target.SchemaMappings[0].Prefix = "new_" },
		func(c *config.Config) { c.Target.SchemaMappings[0].Prefix = "" },
		func(c *config.Config) { c.Target.SchemaMappings = c.Target.SchemaMappings[:1] },
		func(c *config.Config) { c.Policy.PrefixApproval.Ref = "another" },
		func(c *config.Config) { c.Policy.PrefixApproval = nil },
		func(c *config.Config) { c.Target.Namespace = "OTHER" },
	} {
		if r := makePlan(edit); r.Executable || r.PlanHash == p.PlanHash {
			t.Fatal("stale prefix approval")
		}
	}
}

func TestBindingsResolveByIdentityAndCatalogOrdinal(t *testing.T) {
	dst := basicTable(strings.Repeat("表", 43))
	dst.Columns[0].Ordinal = 7
	dst.Columns[0].Name = strings.Repeat("列", 43)
	dst.PrimaryKey[0] = dst.Columns[0].Name
	src := catalog.Source{Kind: "sqlserver", ServerFingerprint: "source", Database: "db", ProductVersion: "16"}
	other := dst.Key()
	other.Schema = "other"
	view := catalog.Object{Kind: "view", Schema: "dbo", Name: "v", Structure: catalog.Structure{
		Dependencies: []catalog.Dependency{
			{Kind: "expression", ObjectID: dst.Key().ID(src), TargetColumn: 7},
			{Kind: "expression", ObjectID: dst.Key().ID(src), TargetColumn: 1},
			{Kind: "expression", ObjectID: other.ID(src)},
			{Kind: "expression"},
		},
	}}
	p := build(t, []catalog.Object{view, dst}, nil)
	slices.Reverse(view.Dependencies)
	q := build(t, []catalog.Object{dst, view}, nil)
	if p.Executable || q.PlanHash != p.PlanHash {
		t.Fatal("unstable or executable review")
	}
	i := slices.IndexFunc(p.Objects, func(e plan.Entry) bool { return e.Kind == "view" })
	bindings := p.Objects[i].Bindings
	base := p.Objects[1-i]
	if len(bindings) != 4 {
		t.Fatal("lost bindings")
	}
	for _, b := range bindings {
		switch {
		case b.ObjectID == other.ID(src):
			if b.Status != "outside_scope" || b.Target != "" {
				t.Fatal("same spelling in another schema resolved to selected object")
			}
		case b.ObjectID == "" || b.TargetColumn == 1:
			if b.Status != "unresolved" || b.Column != "" {
				t.Fatal("absent ordinal or unresolved object matched by position")
			}
		default:
			if b.Status != "mapped" || b.Target != base.TargetName || b.Column != `"`+base.Physical().PrimaryKey[0]+`"` {
				t.Fatal("binding did not use shortened destination")
			}
		}
	}
	p.Objects[i].Bindings[0].Target = "changed"
	p.PlanHash, _ = p.Hash()
	if p.Publish(filepath.Join(t.TempDir(), "changed")) == nil {
		t.Fatal("accepted a self-hashed binding change")
	}
}
