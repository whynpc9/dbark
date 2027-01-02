package inventory

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

func TestDefaultedParameters(t *testing.T) {
	for sql, want := range map[string]string{
		"CREATE FUNCTION f(@a int = 1, @b varchar(10), @c decimal(5,2) = -1.5) RETURNS int AS BEGIN DECLARE @x int = 2; RETURN 1 END": "@a @c",
		"CREATE PROC p @a int, @b int = NULL OUTPUT AS SELECT @c = 1":                                                                 "@b",
		"CREATE PROC p @a AS int = 3, @b int AS SELECT 1":                                                                             "@a",
		"CREATE PROC p @a int /* = 1 */, @b varchar(9) = '@c int = 1' WITH RECOMPILE AS SELECT @a = 1":                                "@b",
		"CREATE PROC p AS DECLARE @a int = 1":                                                                                         "",
		"CREATE FUNCTION f() RETURNS @r TABLE (a int DEFAULT 1) AS BEGIN DECLARE @a int = 1; RETURN END":                              "",
	} {
		got := slices.Sorted(maps.Keys(defaulted(sqlsyntax.Tokens(sqlsyntax.SQLServer, sql, sqlsyntax.Modes{}))))
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %v", sql, got)
		}
	}
}

func TestSplitNames(t *testing.T) {
	for name, want := range map[string]string{"[a b].[c]]d]": "a b|c]d", "x.dbo.t": "x|dbo|t", "srv.x.dbo.t": "srv|x|dbo|t", "x..t": "", "a.": "a", "a+b": "", "": ""} {
		if got := strings.Join(split(name), "|"); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestDecodeIsStrict(t *testing.T) {
	o := Object{Schema: "dbo", Name: "f", QualifiedName: "[dbo].[f]", Kind: ScalarFunction, NativeKind: "sql_scalar_function", Fingerprint: Fingerprint{Features: []string{}}, Dependencies: []Dependency{}}
	source := catalog.Source{Kind: "sqlserver", Database: "d", ServerFingerprint: "s"}
	o.StableID = o.Key().ID(source)
	inv, err := Seal(Snapshot{Source: source, Objects: []Object{o}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := inv.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decode(data); err != nil || got.InventoryHash != inv.InventoryHash {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{`"format_version": 1`, `"format_version": 2`}, {`"name": "f"`, `"name": "g"`}, {`"kind": "scalar_function"`, `"kind": "clr"`},
		{`"inventory_complete": true`, `"inventory_complete": false`}, {`"status"`, `"extra": 1, "status"`}, {`"language"`, `"Language"`},
	} {
		text := strings.Replace(string(data), change[0], change[1], 1)
		if text == string(data) {
			t.Fatal("no such text", change[0])
		}
		if _, err := Decode([]byte(text)); err == nil {
			t.Error("accepted", change)
		}
	}
	inv.Objects[0].StableID = fmt.Sprintf("%064d", 0)
	if _, err := Seal(inv.Snapshot); err == nil {
		t.Error("sealed a wrong id")
	}
}

func TestFeaturesOfStatements(t *testing.T) {
	for sql, want := range map[string]string{
		"WRITETEXT dbo.t.c @p 'x'":                      "text_pointer",
		"SELECT 1; SELECT 2":                            "multiple_result_sets result_set",
		"WHILE @i < 3 SELECT @@SPID":                    "loop multiple_result_sets result_set session_state",
		"DELETE dbo.t OUTPUT deleted.id":                "output_clause result_set writes",
		"DELETE dbo.t OUTPUT deleted.id INTO #x":        "output_clause session_state temp_table writes",
		"SET NOCOUNT ON; SET DATEFIRST 1":               "session_option",
		"BEGIN TRAN; COMMIT":                            "transaction_control",
		"EXEC (@s)":                                     "dynamic_sql",
		"EXEC master..xp_cmdshell 'x'":                  "extended_procedure",
		"SELECT @a = a FROM OPENQUERY(s, 'select 1 a')": "linked_server",
		"RECEIVE TOP (1) * FROM dbo.q":                  "service_broker",
	} {
		text := "CREATE PROC p AS " + sql
		tokens := sqlsyntax.Tokens(sqlsyntax.SQLServer, text, sqlsyntax.Modes{})
		got, _ := observe(outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: text}), tokens)
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %q", sql, got)
		}
	}
}
