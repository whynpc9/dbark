package plan_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

func viewID(o catalog.Object) string {
	return o.Key().ID(catalog.Source{Kind: "sqlserver", ServerFingerprint: "source", Database: "db"})
}

func viewObject(name, query string, refs ...catalog.Object) catalog.Object {
	o := basicTable(name)
	o.Kind = "view"
	o.PrimaryKey = nil
	src := "CREATE VIEW dbo." + name + " AS " + query
	o.DefinitionDigest = artifact.SHA256([]byte(src))
	v := sqlsyntax.FreezeView(sqlsyntax.Source{Dialect: sqlsyntax.SQLServer, SQL: src})
	o.View = &v
	for _, r := range refs {
		o.Dependencies = append(o.Dependencies, catalog.Dependency{Kind: "expression", ObjectID: viewID(r)})
	}
	return o
}

func measuredViews(_ *config.Config, r *profile.Report) {
	r.Record(sqlsyntax.Grammar, profile.Supported, "", "tested view contract")
}

func TestViewOrderAndFrozenProjection(t *testing.T) {
	a := basicTable("orders")
	b := viewObject("projected", "SELECT t.* FROM dbo.orders t WHERE NOT (t.i IS NULL OR t.i < 0)", a)
	v := viewObject("totals", "SELECT CASE WHEN SUM(p.i)>0 THEN AVG(p.i) ELSE 0 END i FROM dbo.projected p LEFT JOIN dbo.orders a ON a.i=p.i GROUP BY p.i", b, a)
	p := build(t, []catalog.Object{v, a, b}, measuredViews)
	if !p.Executable || !slices.Equal(p.ViewOrder, []string{viewID(b), viewID(v)}) {
		t.Fatalf("order %v reasons %v, %v", p.ViewOrder, p.Objects[0].Reasons, p.Objects[1].Reasons)
	}
	d, err := p.DDL()
	if err != nil || strings.Contains(string(d), ".*") || !strings.Contains(string(d), `SELECT T0."i" FROM "MIGRATION_TARGET"."orders" T0`) || !strings.Contains(string(d), "LEFT JOIN") || !strings.Contains(string(d), "NULLIF(") {
		t.Fatal(string(d), err)
	}
	for _, o := range p.Views() {
		if !o.Conversion.Parsed || !o.Conversion.Bound || !o.Conversion.Supported || o.Conversion.Failure != nil {
			t.Fatal(o.Conversion)
		}
	}
	dir := filepath.Join(t.TempDir(), "plan")
	if err := p.Publish(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Read(filepath.Join(dir, "plan.json"), p.PlanHash); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(p.ViewOrder)
	if p.Publish(filepath.Join(t.TempDir(), "reordered")) == nil {
		t.Fatal("modified DAG")
	}
}

func TestViewFailClosed(t *testing.T) {
	a := basicTable("orders")
	for _, query := range []string{
		"WITH c AS (SELECT i FROM orders) SELECT i FROM c",
		"SELECT x FROM dbo.orders",
		"SELECT i FROM elsewhere",
		"SELECT dbo.fn(i) i FROM orders",
		"SELECT i FROM db.dbo.orders",
		"SELECT i+N'-' i FROM orders",
		"SELECT CAST(i AS BIGINT) i FROM orders",
		"SELECT i FROM orders UNION SELECT i FROM orders",
		"SELECT i FROM orders a INNER JOIN orders b ON a.i=b.i",
		"SELECT a.i FROM orders a JOIN orders b ON c.i=b.i JOIN orders c ON c.i=a.i",
	} {
		v := viewObject("v", query, a)
		p := build(t, []catalog.Object{a, v}, measuredViews)
		o := p.Objects[slices.IndexFunc(p.Objects, func(o plan.Entry) bool { return o.Kind == "view" })]
		if p.Executable || o.Decision != plan.Blocked || o.Conversion.Failure == nil || len(o.Conversion.Actions) == 0 || o.Conversion.Failure.Line == 0 {
			t.Fatal(query, o.Conversion)
		}
		if d, err := p.DDL(); err != nil || strings.Contains(string(d), "CREATE VIEW") {
			t.Fatal(query, string(d), err)
		}
	}
	b := viewObject("b", "SELECT i FROM dbo.c")
	c := viewObject("c", "SELECT i FROM dbo.b", b)
	b.Dependencies = []catalog.Dependency{{Kind: "expression", ObjectID: viewID(c)}}
	if p := build(t, []catalog.Object{b, c}, measuredViews); p.Executable || len(p.ViewOrder) != 0 {
		t.Fatal("cyclic dependency accepted")
	}
}

func TestReviewedViewBindsDefinitionDependenciesAndOutput(t *testing.T) {
	a := basicTable("orders")
	v := viewObject("v", "WITH c AS (SELECT i FROM orders) SELECT i FROM c", a)
	o := config.ViewOverride{
		SHA256: strings.Repeat("a", 64),
		Approval: config.ViewApproval{
			ID: viewID(v), SourceDigest: v.DefinitionDigest, Grammar: sqlsyntax.Grammar,
			Target: `"MIGRATION_TARGET"."v"`, Dependencies: []string{viewID(a)},
			Columns: []config.ViewColumn{{Name: "i", Type: "INT"}},
			Ref:     "DBA-7", Reason: "inline CTE", TestRecord: "T-1",
		},
		Definition: sqlsyntax.FreezeView(sqlsyntax.Source{Dialect: sqlsyntax.PostgreSQL, SQL: `SELECT "i" FROM "MIGRATION_TARGET"."orders"`}),
	}
	check := func(edit func(*config.ViewOverride)) plan.Plan {
		return build(t, []catalog.Object{a, v}, func(c *config.Config, r *profile.Report) {
			measuredViews(c, r)
			next := o
			edit(&next)
			c.Policy.ViewOverrides = []config.ViewOverride{next}
		})
	}
	p := check(func(*config.ViewOverride) {})
	if !p.Executable || p.Views()[0].Conversion.Parsed || p.Views()[0].Conversion.SourceFailure.Construct != "WITH" || p.Views()[0].Conversion.OverrideSHA256 != o.SHA256 {
		t.Fatal("override not correctly bound")
	}
	// Even a byte-only edit to the approval invalidates the old hash. A
	// changed expression is bound independently of the raw file digest.
	changedFile := check(func(x *config.ViewOverride) { x.SHA256 = strings.Repeat("b", 64) })
	changedQuery := check(func(x *config.ViewOverride) {
		x.Definition = sqlsyntax.FreezeView(sqlsyntax.Source{Dialect: sqlsyntax.PostgreSQL, SQL: `SELECT "i"+0 AS "i" FROM "MIGRATION_TARGET"."orders"`})
	})
	if !changedFile.Executable || !changedQuery.Executable || changedFile.PlanHash == p.PlanHash || changedQuery.PlanHash == p.PlanHash ||
		changedQuery.Views()[0].Conversion.SelectHash == p.Views()[0].Conversion.SelectHash {
		t.Fatal("view approvals or SQL not bound to plan")
	}
	for i, f := range []func(*config.ViewOverride){
		func(x *config.ViewOverride) { x.Approval.Grammar = "different" },
		func(x *config.ViewOverride) { x.Definition.Grammar = "different" },
		func(x *config.ViewOverride) { x.Approval.SourceDigest = strings.Repeat("b", 64) },
		func(x *config.ViewOverride) { x.Approval.Target = "OTHER" },
		func(x *config.ViewOverride) { x.Approval.Dependencies = []string{} },
		func(x *config.ViewOverride) { x.Approval.Columns = []config.ViewColumn{{Name: "i", Type: "BIGINT"}} },
		func(x *config.ViewOverride) {
			x.Definition = sqlsyntax.FreezeView(sqlsyntax.Source{Dialect: sqlsyntax.PostgreSQL, SQL: `SELECT "i" FROM "private"."orders"`})
		},
	} {
		if check(f).Executable {
			t.Fatal("unsafe override", i)
		}
	}
}
