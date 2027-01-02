package twin

import (
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

// All executed DML is confined to a third disposable lab database. The
// source snapshot of the twin test is not altered or invoked.
func checkTransitions(t *testing.T, server testkit.Database) {
	ctx := t.Context()
	server.SQL(t, `CREATE DATABASE bindings39 COLLATE Latin1_General_100_BIN2
GO
USE bindings39
GO
SET QUOTED_IDENTIFIER ON
SET ANSI_NULLS ON
GO
CREATE TABLE dbo.Host(id int PRIMARY KEY)
CREATE TABLE dbo.Ordinary(id int PRIMARY KEY)
CREATE TABLE dbo.Sink(id int)
CREATE TABLE dbo.[inserted](id int)
CREATE TABLE dbo.[deleted](id int)
GO
CREATE TRIGGER dbo.mixed ON dbo.Host AFTER INSERT AS INSERT dbo.Sink(id) SELECT id FROM InSeRtEd
GO
CREATE TRIGGER dbo.qualified ON dbo.Ordinary AFTER DELETE AS INSERT dbo.Sink(id) SELECT id FROM dbo.[deleted]
GO
CREATE TRIGGER dbo.unbound ON dbo.Ordinary AFTER INSERT AS INSERT dbo.Sink(id) SELECT id FROM other.[inserted]
GO
CREATE TRIGGER dbo.external39 ON dbo.Ordinary AFTER UPDATE AS INSERT dbo.Sink(id) SELECT id FROM master..[deleted]
GO`)
	db, err := source.Open(source.SQLServer, strings.Replace(server.DSN("sa", server.Password), "database=master", "database=bindings39", 1), server.CAFile)
	if err != nil {
		t.Fatal("isolated collation fixture")
	}
	defer db.Close()
	_, mixedErr := db.ExecContext(ctx, "INSERT dbo.Host(id) VALUES(1)")
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM dbo.Sink").Scan(&n); err != nil {
		t.Fatal("twin row count")
	}
	if mixedErr != nil || n != 1 {
		t.Fatal("missing mixed-case transition rows")
	}
	inv, err := catalog.InspectSQLServer(ctx, db, []string{"dbo"}, nil)
	if err != nil || !inv.Complete {
		t.Fatal("data inspection", inv.Gaps)
	}
	prog, err := inventory.Inspect(ctx, db, "sqlserver", []string{"dbo"})
	if err != nil || !prog.Complete {
		t.Fatal("program inspection", prog.Gaps)
	}
	checked := 0
	for _, o := range inv.Objects {
		if o.Kind != "sql_trigger" {
			continue
		}
		checked++
		local := slices.Contains(o.Dependencies, catalog.Dependency{Kind: catalog.TriggerTransition})
		if local != (o.Name == "mixed") {
			t.Error("data transition classification", o.Name, local)
		}
		mod, ok := prog.Find(o.StableID)
		if !ok || mod.Trigger == nil || mod.Trigger.TransitionRules != catalog.TriggerTransition {
			t.Fatal("unbound program trigger")
		}
		has := func(name, state string) bool {
			return slices.ContainsFunc(mod.Dependencies, func(d inventory.Dependency) bool {
				return strings.EqualFold(name, d.Name) && d.Catalog && d.State == state
			})
		}
		switch o.Name {
		case "qualified":
			if !has("deleted", inventory.Resolved) {
				t.Error("lost real table")
			}
		case "unbound":
			if !has("inserted", inventory.Missing) {
				t.Error("lost unresolved reference")
			}
		case "external39":
			if !has("deleted", inventory.External) {
				t.Error("lost cross-database dependency")
			}
		case "mixed":
			if len(mod.Dependencies) != 1 {
				t.Error("program transition classification")
			}
		}
	}
	if checked != 4 {
		t.Fatal("incomplete trigger fixture")
	}
	// Synthetic raw catalog rows cover fields that cannot all be produced
	// by a local instance without configuring external servers.
	for _, edit := range []string{"", "referencing_class=12", "referenced_class=6", "referenced_id=0", "referenced_id=9",
		"referenced_server_name=N'server'", "referenced_database_name=N'db'", "referenced_schema_name=N'dbo'",
		"referenced_schema_name=N''", "is_caller_dependent=1", "is_ambiguous=1", "referencing_minor_id=1", "referenced_minor_id=1",
		"referenced_entity_name=N'inserted '", "referenced_entity_name=N'inserted_more'", "referenced_entity_name=N'insérted'", "referenced_entity_name=N'ınserted'", "referenced_entity_name=N'inſerted'"} {
		list := []string{"referencing_class=1", "referenced_class=1", "referenced_id=NULL", "referenced_server_name=NULL", "referenced_database_name=NULL", "referenced_schema_name=NULL", "is_caller_dependent=0", "is_ambiguous=0", "referencing_minor_id=0", "referenced_minor_id=0", "referenced_entity_name=N'inserted'"}
		if edit != "" {
			key, _, _ := strings.Cut(edit, "=")
			for i, v := range list {
				if strings.HasPrefix(v, key+"=") {
					list[i] = edit
				}
			}
		}
		var local int
		q := "SELECT " + catalog.SQLServerTransitionCase + " FROM (SELECT " + strings.Join(list, ",") + ") d"
		if err := db.QueryRowContext(ctx, q).Scan(&local); err != nil || (local == 1) != (edit == "") {
			t.Error("raw dependency discriminator", edit)
		}
	}
}
