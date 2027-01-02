package outline_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
	"github.com/whynpc9/dbark/internal/testkit"
)

// The servers compile every corpus object, so the samples are real syntax, and
// their catalogs return the text that prog inspect will see. Only these fixed,
// disposable scripts are executed.
func TestCatalog(t *testing.T) {
	t.Parallel()
	for _, d := range []sqlsyntax.Dialect{sqlsyntax.SQLServer, sqlsyntax.PostgreSQL} {
		t.Run(string(d), func(t *testing.T) {
			t.Parallel()
			db := testkit.StartDatabase(t, string(d))
			setup, err := os.ReadFile("testdata/" + string(d) + ".setup.sql")
			if err != nil {
				t.Fatal(err)
			}
			db.SQL(t, string(setup))
			if d == sqlsyntax.SQLServer {
				// OPENQUERY needs a linked server when p_dispatch is created.
				db.SQL(t, `EXEC sp_addlinkedserver @server = N'remote_srv', @srvproduct = N'', @provider = N'MSOLEDBSQL', @datasrc = N'localhost';
					EXEC sp_addlinkedsrvlogin 'remote_srv', 'false', NULL, 'sa', '`+db.Password+`';`)
			}
			checked := 0
			for _, s := range corpus(t) {
				if filepath.Dir(s.File) != string(d) {
					continue
				}
				src := source(t, s.File)
				want := outline.Build(src)
				got := ""
				if d == sqlsyntax.SQLServer {
					db.SQL(t, "SET QUOTED_IDENTIFIER ON;\nGO\n"+src.SQL)
					// The newest module, whatever its type or parent.
					const newest = `FROM sys.sql_modules m
						LEFT JOIN sys.objects o ON o.object_id = m.object_id LEFT JOIN sys.triggers t ON t.object_id = m.object_id
						WHERE m.uses_quoted_identifier = 1 ORDER BY COALESCE(o.create_date, t.create_date) DESC, m.object_id DESC`
					got = db.SQL(t, "SELECT TOP (1) CAST(m.definition AS nvarchar(4000)) "+newest)
					known := names(want)
					// The catalog also lists names that are not objects: the alias
					// in UPDATE o ... FROM orders o, and the trigger tables.
					known["o"] = s.File == "sqlserver/p_legacy.sql"
					known["inserted"], known["deleted"] = s.Kind == "trigger", s.Kind == "trigger"
					for _, dep := range strings.Fields(db.SQL(t, `SELECT CONCAT(referenced_server_name+'.', referenced_database_name+'.', referenced_schema_name+'.', referenced_entity_name)
						FROM sys.sql_expression_dependencies WHERE referenced_class = 1 AND referencing_id = (SELECT TOP (1) m.object_id `+newest+`);`)) {
						if !known[strings.ToLower(dep)] {
							t.Errorf("%s: the catalog depends on %s, the outline does not", s.File, dep)
						}
						checked++
					}
				} else {
					db.SQL(t, src.SQL)
					got = db.SQL(t, `SELECT pg_get_functiondef(oid) FROM pg_proc WHERE pronamespace = 'public'::regnamespace ORDER BY oid DESC LIMIT 1;`)
				}
				name := want.Object.Name[len(want.Object.Name)-1]
				if !strings.Contains(strings.ToLower(got), strings.ToLower(name)) {
					t.Fatalf("%s: read back another object", s.File)
				}
				back := outline.Build(outline.Source{Dialect: d, SQL: got})
				if back.Status != outline.Complete || back.Object.Kind != s.Kind || !reflect.DeepEqual(ids(back), ids(want)) || !reflect.DeepEqual(writes(back), writes(want)) {
					t.Errorf("%s: the catalog text has another outline: %v %v", s.File, back.Status, back.Problems)
				}
				if got != src.SQL {
					t.Logf("%s: the catalog reformatted the definition", s.File)
				}
			}
			if d == sqlsyntax.SQLServer {
				if t.Logf("%d catalog dependencies compared", checked); checked < 30 {
					t.Error("too few catalog dependencies")
				}
				t.Run("conversation_group", func(t *testing.T) { checkConversationGroup(t, db) })
			}
		})
	}
}

func checkConversationGroup(t *testing.T, db testkit.Database) {
	// Create the queue in a user database, outside the fixture's master.
	db.SQL(t, `CREATE DATABASE broker_test;
GO
USE broker_test;
GO
CREATE QUEUE dbo.Inbox;
GO
CREATE PROC dbo.read_group AS
    DECLARE @g uniqueidentifier;
    GET CONVERSATION GROUP @g FROM dbo.Inbox;
    WAITFOR (GET CONVERSATION GROUP @g FROM dbo.[Inbox]), TIMEOUT 1;`)
	back := db.SQL(t, `SELECT CAST(definition AS nvarchar(4000)) FROM broker_test.sys.sql_modules
		WHERE object_id = OBJECT_ID(N'broker_test.dbo.read_group');`)
	o := outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: back})
	if o.Status != outline.Complete || len(o.Accesses) != 2 {
		t.Fatalf("conversation group: %s %+v %+v", o.Status, o.Accesses, o.Problems)
	}
	for _, a := range o.Accesses {
		if a.Mode != "read" || a.Kind != "relation" || strings.Join(a.Name, ".") != "dbo.Inbox" {
			t.Errorf("queue read: %+v", a)
		}
	}
}

// names lists everything that an outline refers to outside the module.
func names(o *outline.Outline) map[string]bool {
	out := map[string]bool{}
	add := func(name []string) { out[strings.ToLower(strings.Join(name, "."))] = true }
	for _, a := range o.Accesses {
		if a.Kind == "relation" {
			add(a.Name)
		}
	}
	for _, c := range o.Calls {
		add(c.Name)
	}
	return out
}

// SQL Server accepts whitespace and split operators that other lexers reject.
// A wrong class here would hide a statement or join two words.
func TestServerLexing(t *testing.T) {
	t.Parallel()
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, "CREATE TABLE dbo.t (a int);")
	for _, sql := range []string{
		"CREATE PROC p AS SELECT\u00a01\u3000DELETE\u200bFROM\u2028dbo.t",
		"CREATE PROC p AS SELECT 1 -- IF\rDELETE FROM dbo.t",
		"CREATE PROC p AS SELECT 1 -- IF\u2028 still a comment\nDELETE FROM dbo.t",
		"CREATE PROC p AS IF 1 > = 1 AND 1 ! = 2 AND 1 < > 2 DELETE FROM dbo.t",
		"CREATE PROC p @a AS int AS DECLARE @b int;WITH c AS (SELECT a FROM dbo.t) DELETE FROM c",
		"CREATE PROC p AS SELECT 1 x again: DELETE FROM dbo.t GOTO again",
		"CREATE PROC p AS IF 1 = 1 SELECT 1; ELSE DELETE FROM dbo.t",
		"CREATE PROC p AS SELECT 1a, 1.e2, $1.5, 0xAB DELETE dbo . t",
	} {
		db.SQL(t, "DROP PROCEDURE IF EXISTS p;\nGO\n"+sql)
		o := outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: sql})
		if o.Status != outline.Complete || len(writes(o)) != 1 {
			t.Errorf("%q: %s %q %+v", sql, o.Status, writes(o), o.Problems)
		}
	}
}
