package twin

import (
	"errors"
	"slices"
	"testing"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

func procInput(body string) (*difftest.Contract, inventory.Object, []byte) {
	src := "CREATE PROCEDURE dbo.p @n int OUTPUT AS BEGIN " + body + " END"
	q := outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: src})
	c := &difftest.Contract{StableID: "p", Name: "p", Schema: "dbo", Outline: q, Parameters: []difftest.Field{{Source: "n", Output: true, Column: catalog.Column{Type: "int"}}}}
	o := inventory.Object{StableID: "p", Kind: inventory.Procedure, Name: "p", Schema: "dbo", Security: &inventory.Security{ExecuteAs: "caller"},
		Session: &inventory.Session{QuotedIdentifier: true}, Fingerprint: inventory.Fingerprint{Complete: true, Features: []string{"writes"}},
		Definition: inventory.Definition{State: inventory.Readable, SHA256: q.SourceSHA256}, Dependencies: []inventory.Dependency{
			{Schema: "dbo", Name: "T", Kind: "table", StableID: "t", State: inventory.Resolved, Catalog: true, Parsed: true, Uses: []string{"read", "write"}}}}
	return c, o, []byte(src)
}

func TestProcedureBoundaries(t *testing.T) {
	const update = "UPDATE dbo.T SET v=1; "
	for _, v := range []struct {
		body                   string
		accepted, count, final bool
	}{
		{update, true, false, true},
		{"SET NOCOUNT ON; " + update, true, false, true},
		{"SET NOCOUNT, XACT_ABORT ON; " + update, true, false, true},
		{"SET XACT_ABORT OFF; " + update, true, false, true},
		{"SET ROWCOUNT 1; " + update, false, false, false},
		{"SET IMPLICIT_TRANSACTIONS ON; " + update, false, false, false},
		{update + "SET @n=@@ROWCOUNT;", true, true, false},
		{update + "SET @n=@@ROWCOUNT; SET @n=0;", true, false, false},
		{update + "SET @n=@@ROWCOUNT+1;", true, false, false},
		{update + "SET @n=1; SET @n=@@ROWCOUNT;", true, false, false},
		{update + "IF 1=1 SET @n=@@ROWCOUNT;", true, false, false},
		{"IF 1=1 RETURN; " + update + "SET @n=@@ROWCOUNT;", true, false, false},
		{update + "SET @n=@@ROWCOUNT; IF 1=1 RETURN;", true, true, false},
		{"IF 1=1 RETURN; " + update, true, false, false},
		{update + "COMMIT TRANSACTION; BEGIN TRANSACTION;", true, false, false},
		{update + "ROLLBACK TRAN; THROW 50001,'test',1;", true, false, false},
		{update + "RAISERROR ('test',16,1);", true, false, false},
		{update + "RAISERROR ('test',9,1);", false, false, false},
		{update + "RAISERROR ('test',20,1) WITH LOG;", false, false, false},
		{update + "SAVE TRANSACTION point1;", false, false, false},
		{update + "BEGIN DISTRIBUTED TRANSACTION;", false, false, false},
		{update + "RETURN 1;", false, false, false},
		{"SELECT x FROM dbo.T; EXEC dbo.other;", false, false, false},
		{"UPDATE T SET v=0;", false, false, false},
		{"SELECT v INTO dbo.Other FROM dbo.T;", false, false, false},
		{"SELECT @@SPID AS n;", false, false, false},
		{"SELECT GETDATE() AS n;", false, false, false},
	} {
		c, o, src := procInput(v.body)
		p, err := Procedure(c, o, src)
		if (err == nil) != v.accepted || v.accepted && (slices.Contains(p.CountParams, "n") != v.count || p.LastDML != v.final) {
			t.Error(v.body, "unexpected decision", err)
		}
	}
	for _, change := range []func(*inventory.Object){
		func(o *inventory.Object) { o.Security.ExecuteAs = "owner" },
		func(o *inventory.Object) { o.Fingerprint.Complete = false },
		func(o *inventory.Object) { o.Dependencies[0].Catalog = false },
		func(o *inventory.Object) { o.Dependencies[0].Server = "external" },
		func(o *inventory.Object) { o.Dependencies[0].Kind = "view" },
		func(o *inventory.Object) { o.Dependencies[0].Uses = []string{"read"} },
		func(o *inventory.Object) { o.Fingerprint.Features = []string{"dynamic_sql"} },
		func(o *inventory.Object) { o.Definition.SHA256 = "old" },
	} {
		c, o, src := procInput(update)
		change(&o)
		if _, err := Procedure(c, o, src); !errors.Is(err, ErrProcedure) {
			t.Fatal("unproven source accepted")
		}
	}
}

func TestProcedureErrorChain(t *testing.T) {
	a := mssql.Error{Number: 50000, Class: 16, Message: "fragment"}
	b := mssql.Error{Number: 266, Class: 16}
	if f := procedureFailure(mssql.Error{All: []mssql.Error{a, b}}); f == nil || f.Category != difftest.UserRaised || f.Message != "fragment" {
		t.Fatal("lost primary error")
	}
	if f := procedureFailure(mssql.Error{All: []mssql.Error{a, a}}); f == nil || f.Category != difftest.OtherError {
		t.Fatal("ambiguous failure accepted")
	}
}
