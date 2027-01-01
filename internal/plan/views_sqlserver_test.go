package plan_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestViewSQLServerRefusals(t *testing.T) {
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, `CREATE DATABASE views23
GO
USE views23
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
SET ANSI_PADDING ON
SET ANSI_WARNINGS ON
SET ARITHABORT ON
SET CONCAT_NULL_YIELDS_NULL ON
SET NUMERIC_ROUNDABORT OFF
CREATE TABLE dbo.items (id INT NOT NULL PRIMARY KEY)
GO
CREATE FUNCTION dbo.fn_amount(@i INT) RETURNS INT AS BEGIN RETURN @i+1 END
GO
CREATE FUNCTION dbo.fn_discount(@i INT) RETURNS INT AS BEGIN RETURN @i-1 END
GO
CREATE VIEW dbo.uses_fn AS SELECT dbo.fn_amount(id) AS i FROM dbo.items
GO
CREATE VIEW dbo.uses_two AS SELECT dbo.fn_amount(id)+dbo.fn_discount(id) AS i FROM dbo.items
GO
CREATE VIEW dbo.qualified_fn AS SELECT views23.dbo.fn_amount(id) AS i FROM dbo.items
GO
CREATE VIEW dbo.cross_db AS SELECT id FROM views23.dbo.items
GO
CREATE VIEW dbo.opaque AS WITH s AS (SELECT dbo.fn_amount(id) AS i FROM dbo.items) SELECT i FROM s
GO
CREATE VIEW dbo.frozen AS SELECT * FROM dbo.items
GO
ALTER TABLE dbo.items ADD new_column INT
GO
CREATE VIEW dbo.indexed23 WITH SCHEMABINDING AS SELECT id FROM dbo.items
GO
CREATE UNIQUE CLUSTERED INDEX idx23 ON dbo.indexed23(id)
GO
CREATE VIEW dbo.secret AS SELECT 'NEVER_COPY_VIEW' AS label
GO
SET QUOTED_IDENTIFIER OFF
GO
CREATE VIEW dbo.unsafe_session AS SELECT id FROM dbo.items`)
	dsn := strings.Replace(db.DSN("sa", db.Password), "database=master", "database=views23", 1)
	pool, err := source.Open(source.SQLServer, dsn, db.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	legacy, err := catalog.InspectGeneratorSQLServer(t.Context(), pool, []string{"dbo"}, nil)
	if err != nil || !legacy.Complete {
		t.Fatal(err, legacy.Gaps)
	}
	if !slices.ContainsFunc(legacy.Objects, func(o catalog.Object) bool {
		return o.Name == "uses_two" && len(o.Dependencies) == 2 && slices.Contains(o.Dependencies, catalog.Dependency{Kind: "expression"})
	}) {
		t.Fatal("v4 inventory lost the single anonymous edge for two calls")
	}
	inv, err := catalog.InspectSQLServer(t.Context(), pool, []string{"dbo"}, nil)
	if err != nil || !inv.Complete {
		t.Fatal(err, inv.Gaps)
	}
	raw, err := json.Marshal(inv)
	if err != nil || strings.Contains(string(raw), "NEVER_COPY_VIEW") {
		t.Fatal("unreviewed literal published")
	}
	c, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Build(inv, c, r)
	if err != nil || p.Executable {
		t.Fatal(err)
	}
	want := map[string]string{
		"uses_fn": "unsafe_dependency", "uses_two": "unsafe_dependency", "opaque": "unsafe_dependency",
		"qualified_fn": "unsafe_dependency", "cross_db": "unsafe_dependency", "frozen": "projection_width",
		"indexed23": "indexed_view", "secret": "literal_requires_review", "unsafe_session": "view_session_options",
	}
	amount := find(t, p, "fn_amount").StableID
	discount := find(t, p, "fn_discount").StableID
	functions := map[string][]string{"uses_fn": {amount}, "opaque": {amount}, "uses_two": {amount, discount}}
	slices.Sort(functions["uses_two"])
	for _, o := range p.Objects {
		if o.Kind != "view" {
			continue
		}
		v := o.Conversion
		if v == nil || v.ID != o.StableID || v.Failure == nil || v.Failure.Reason != want[o.Name] || o.Decision != plan.Blocked || len(v.Actions) == 0 {
			t.Errorf("%s: %+v, %v", o.Name, v, o.Reasons)
		}
		if (o.Name == "qualified_fn" || o.Name == "cross_db") && !slices.ContainsFunc(o.Bindings, func(b plan.Binding) bool {
			return b.Kind == "expression" && b.Status == "unresolved" && b.ObjectID == "" && b.Target == ""
		}) {
			t.Errorf("%s: expected an anonymous reference", o.Name)
		}
		var candidates []string
		for _, b := range o.Bindings {
			if b.ObjectID == amount || b.ObjectID == discount {
				if b.Kind != "ambiguous_function" || b.Status != "unresolved" || b.Target != "" {
					t.Errorf("candidate treated as a binding in %s", o.Name)
				}
				candidates = append(candidates, b.ObjectID)
			}
		}
		expected := functions[o.Name]
		if !slices.Equal(candidates, expected) {
			t.Errorf("%s: expected %d local function candidates, got %d", o.Name, len(expected), len(candidates))
		}
		delete(want, o.Name)
	}
	if len(want) > 0 || len(p.Views()) > 0 {
		t.Fatal("incomplete refusals", want)
	}
}
