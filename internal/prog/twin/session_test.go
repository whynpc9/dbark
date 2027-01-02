package twin

import (
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

const sessionSource = `CREATE TABLE dbo.Fresh (id int IDENTITY(5,3) NOT NULL PRIMARY KEY, v int NULL)
GO
CREATE TABLE dbo.Child (id bigint IDENTITY(-1,-1) NOT NULL PRIMARY KEY, fresh int NOT NULL REFERENCES dbo.Fresh(id), v int NULL)
GO
CREATE TABLE dbo.Used (id int IDENTITY(1,1) NOT NULL PRIMARY KEY, v int NULL)
GO
CREATE TABLE dbo.Log (v int)
GO
CREATE TRIGGER dbo.tr ON dbo.Used AFTER INSERT, DELETE AS INSERT dbo.Log VALUES (1)
GO
DISABLE TRIGGER dbo.tr ON dbo.Used
GO
INSERT dbo.Used (v) VALUES (1), (2)
GO
ENABLE TRIGGER dbo.tr ON dbo.Used
GO
CREATE FUNCTION dbo.f(@v int) RETURNS decimal(38,0) AS
BEGIN
  RETURN IDENT_CURRENT('dbo.Fresh') * @v + (SELECT COUNT(*) FROM dbo.Used) + (SELECT COUNT(*) FROM dbo.Child)
END`

// Explicit identity values, triggers, foreign keys and a refused fixture
// leave nothing behind, neither for the next case nor for the twin's owner.
func TestCasesLeaveNoTraceSQLServer(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	t.Parallel()
	server := testkit.StartDatabase(t, "sqlserver")
	// Each database must supply its own trigger parent IDs. Changing just
	// the source label on an inspected inventory leaves stale bindings.
	open := func(name string) *sql.DB {
		t.Helper()
		server.SQL(t, "CREATE DATABASE "+name+"\nGO\nUSE "+name+"\nGO\n"+sessionSource)
		db, err := source.Open(source.SQLServer, strings.Replace(server.DSN("sa", server.Password), "database=master", "database="+name, 1), server.CAFile)
		if err != nil {
			t.Fatal("could not open loopback fixture")
		}
		return db
	}
	ctx := t.Context()
	original := open("original36")
	t.Cleanup(func() { original.Close() })
	seen, err := inventory.Inspect(ctx, original, "sqlserver", []string{"dbo"})
	if err != nil || !seen.Complete {
		t.Fatal("source inventory", err, seen.Gaps)
	}
	db := open("twin36")
	s := &Session{db: db, root: &workspace.Root{Inventory: seen.Inventory}}
	t.Cleanup(func() { s.Close() })
	if s.reg.Source, _, err = identify(ctx, original); err != nil {
		t.Fatal(err)
	}
	if s.conn, err = db.Conn(ctx); err != nil {
		t.Fatal(err)
	}
	if s.reg.Twin, _, err = identify(ctx, s.conn); err != nil {
		t.Fatal(err)
	}
	if err := s.check(ctx); err != nil {
		t.Fatal(err)
	}
	s.expected = Expected{Inventory: seen.Inventory, Routines: seen.Objects}
	stale := s.expected
	stale.Inventory.Source.Database = s.reg.Twin.Database
	if err := matches(ctx, db, stale); !errors.Is(err, ErrDefinition) {
		t.Fatal("accepted a trigger parent from the wrong database", err)
	}
	live, err := catalog.InspectSQLServer(ctx, original, []string{"dbo"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	integer := catalog.Column{Name: "v", Type: "int", MaxBytes: 4, Precision: 10}
	s.contract = &difftest.Contract{Schema: "dbo", Name: "f", Parameters: []difftest.Field{{Source: "v", Column: integer}},
		Returns: difftest.Field{Column: catalog.Column{Type: "decimal", MaxBytes: 17, Precision: 38}}}
	for _, name := range []string{"Child", "Fresh", "Used"} {
		for _, o := range live.Objects {
			if o.Kind != "table" || o.Name != name {
				continue
			}
			s.expected.Tables = append(s.expected.Tables, o)
			tab := difftest.Table{Schema: "dbo", Name: name}
			for _, c := range o.Columns {
				tab.Columns = append(tab.Columns, difftest.Field{Source: c.Name, Column: c, Identity: c.Name == "id"})
			}
			s.contract.Tables = append(s.contract.Tables, tab)
		}
	}
	if len(s.contract.Tables) != 3 {
		t.Fatal("fixture tables", len(s.contract.Tables))
	}
	state := func() (out string) {
		t.Helper()
		err := db.QueryRowContext(ctx, `SELECT CONCAT((SELECT STRING_AGG(CONCAT(OBJECT_NAME(object_id),'=',CONVERT(varchar(40),last_value)),',') WITHIN GROUP (ORDER BY object_id) FROM sys.identity_columns WHERE OBJECTPROPERTY(object_id,'IsUserTable')=1),
			' rows=',(SELECT COUNT(*) FROM dbo.Used),' log=',(SELECT COUNT(*) FROM dbo.Log),' off=',(SELECT COUNT(*) FROM sys.triggers WHERE is_disabled=1),(SELECT COUNT(*) FROM sys.foreign_keys WHERE is_disabled=1 OR is_not_trusted=1))`).Scan(&out)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := state()
	if !strings.Contains(before, "Used=2") || !strings.Contains(before, "Fresh=,") {
		t.Fatal("fixture", before)
	}
	if err := s.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	run := func(child, fresh, used [][]any) difftest.Outcome {
		t.Helper()
		o, err := s.Run(ctx, difftest.Call{Arguments: []any{int64(1)}, Omitted: []bool{false}, Rows: [][][]any{child, fresh, used}})
		if err != nil {
			t.Fatal(err)
		}
		if got := state(); got != before {
			t.Fatalf("the twin changed\nfrom %s\n  to %s", before, got)
		}
		return o
	}
	value := func(o difftest.Outcome, want string) {
		t.Helper()
		if o.Setup != nil || len(o.Results) != 1 || o.Results[0].Value != want {
			t.Fatalf("want %s, got %+v", want, o)
		}
	}
	rows := func(r ...[]any) [][]any { return r }
	// No row of Fresh has the id 9: foreign keys do not limit a fixture.
	value(run(rows([]any{int64(-9000000000), int64(9), nil}), rows([]any{int64(2147483647), int64(1)}), nil), "2147483648")
	value(run(nil, rows([]any{int64(7), nil}), rows([]any{int64(100), int64(1)}, []any{int64(50), nil})), "9")
	// The same id twice. The session may still hold IDENTITY_INSERT.
	if o := run(nil, rows([]any{int64(7), nil}, []any{int64(7), nil}), nil); o.Setup == nil || o.Setup.Category != difftest.Constraint || len(o.Results) != 0 {
		t.Fatalf("%+v", o)
	}
	value(run(nil, rows([]any{int64(7), nil}), rows([]any{int64(1), nil})), "8")
	if err := s.End(ctx); err != nil {
		t.Fatal(err)
	}
	// Somebody else used the twin meanwhile.
	if _, err := db.ExecContext(ctx, "SET XACT_ABORT ON; BEGIN TRAN; INSERT dbo.Fresh (v) VALUES (1); ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := s.End(ctx); !errors.Is(err, ErrDirty) {
		t.Fatal("a moved counter went unnoticed", err)
	}
}
