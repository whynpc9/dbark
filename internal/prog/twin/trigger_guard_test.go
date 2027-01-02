package twin

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

const triggerSchema = `CREATE TABLE dbo.Lines(id int PRIMARY KEY, qty int NULL)
CREATE TABLE dbo.Events(id int, old_qty int, new_qty int)
CREATE TABLE dbo.Stats(id int)
CREATE TABLE dbo.Trace(id int, depth int)
GO
CREATE VIEW dbo.LineView AS SELECT id,qty FROM dbo.Lines
GO
CREATE TRIGGER dbo.tr_lines ON dbo.Lines AFTER UPDATE AS BEGIN
 SET NOCOUNT ON;
 INSERT dbo.Events(id,old_qty,new_qty) SELECT i.id,d.qty,i.qty FROM inserted i JOIN deleted d ON d.id=i.id;
END
GO
CREATE TRIGGER dbo.tr_events ON dbo.Events AFTER INSERT AS
 INSERT dbo.Stats(id) SELECT id FROM inserted
GO
CREATE TRIGGER dbo.tr_trace ON dbo.Trace AFTER INSERT AS BEGIN
 IF EXISTS (SELECT 1 FROM inserted WHERE depth<3)
 INSERT dbo.Trace(id,depth) SELECT id,depth+1 FROM inserted WHERE depth<3;
END
GO
CREATE TRIGGER dbo.tr_view ON dbo.LineView INSTEAD OF INSERT AS
 INSERT dbo.Lines(id,qty) SELECT id,qty FROM inserted
GO
CREATE TRIGGER dbo.tr_table ON dbo.Stats INSTEAD OF DELETE AS
 DELETE dbo.Stats WHERE id IN (SELECT id FROM deleted)
GO
CREATE TRIGGER dbo.tr_unsafe ON dbo.Trace AFTER DELETE AS EXEC(N'SELECT 1')
GO
DISABLE TRIGGER dbo.tr_unsafe ON dbo.Trace
GO
`

// Use two databases on the same disposable loopback instance. The parent
// stable ids must differ. Neither database is a migration or shared source.
func TestTriggerSourceSettingsSQLServer(t *testing.T) {
	server := testkit.StartDatabase(t, "sqlserver")
	open := func(name string) *sql.DB {
		t.Helper()
		server.SQL(t, "CREATE DATABASE "+name+"\nGO\nALTER DATABASE "+name+" SET RECURSIVE_TRIGGERS ON\nGO\nUSE "+name+"\nGO\n"+triggerSchema)
		db, err := source.Open(source.SQLServer, strings.Replace(server.DSN("sa", server.Password), "database=master", "database="+name, 1), server.CAFile)
		if err != nil {
			t.Fatal("could not open loopback fixture")
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	ctx := t.Context()
	original, lab := open("original39"), open("twin39")
	r, err := inventory.Inspect(ctx, original, "sqlserver", []string{"dbo"})
	if err != nil || !r.Complete || !r.Environment.NestedTriggers || !r.Environment.RecursiveTriggers {
		t.Fatal("missing settings", r.Gaps)
	}
	graph, err := triage.Build(r.Inventory, triage.Exclusions{})
	if err != nil {
		t.Fatal(err)
	}
	var want Expected
	want.Inventory = r.Inventory
	get := func(name string) inventory.Object {
		t.Helper()
		for _, o := range r.Objects {
			if o.Name == name {
				return o
			}
		}
		t.Fatal("missing object", name)
		return inventory.Object{}
	}
	for _, name := range []string{"tr_lines", "tr_events", "tr_trace", "tr_view", "tr_table", "tr_unsafe"} {
		o := get(name)
		text, ok := r.Text(o.StableID)
		q, err := o.Outline(r.Source, text)
		if err != nil || !ok {
			t.Fatal("definition", name)
		}
		err = CheckTrigger(r.Inventory, o, q, []byte(text))
		if name == "tr_table" || name == "tr_unsafe" {
			if err == nil {
				t.Error("unsafe trigger allowed", name)
			}
			continue
		}
		if err != nil {
			t.Errorf("refused %s: %v %v", name, r.TriggerBlockers(o), o.Fingerprint.Features)
		}
		if CheckTrigger(r.Inventory, o, q, []byte(text+" ")) == nil {
			t.Error("changed source accepted")
		}
		want.Routines = append(want.Routines, o)
	}
	root, child, recur := get("tr_lines"), get("tr_events"), get("tr_trace")
	line, ok := graph.Find(root.StableID)
	if !ok || !slices.Equal(line.Needs, []string{child.StableID}) || line.Order < 1 {
		t.Fatal("lost implicit firing dependency", line)
	}
	if deps := r.RuntimeDependencies(recur); len(deps) != 1 || !slices.Equal(deps[0].Uses, []string{"trigger_on", "write"}) {
		t.Error("self writes should not form a graph cycle")
	}
	if err := matches(ctx, lab, want); err != nil {
		t.Fatal("identical twin", err)
	}
	mismatch := func() {
		t.Helper()
		if err := matches(ctx, lab, want); !errors.Is(err, ErrDefinition) {
			t.Error("accepted source settings drift", err)
		}
	}
	server.SQL(t, "ALTER DATABASE twin39 SET RECURSIVE_TRIGGERS OFF")
	mismatch()
	changed, err := inventory.Inspect(ctx, lab, "sqlserver", []string{"dbo"})
	if err != nil || changed.Environment.RecursiveTriggers {
		t.Fatal("recursive setting")
	}
	test := r.Inventory
	test.Environment.RecursiveTriggers = false
	if !slices.Contains(test.TriggerBlockers(recur), "trigger_recursion_disabled") {
		t.Error("recursive trigger with recursion off")
	}
	server.SQL(t, "ALTER DATABASE twin39 SET RECURSIVE_TRIGGERS ON\nGO\nUSE twin39\nGO\nDISABLE TRIGGER dbo.tr_lines ON dbo.Lines")
	mismatch()
	server.SQL(t, "USE twin39\nGO\nENABLE TRIGGER dbo.tr_lines ON dbo.Lines")
	if err := matches(ctx, lab, want); err != nil {
		t.Fatal("enabled trigger", err)
	}
	server.SQL(t, "EXEC sp_configure 'nested triggers',0\nGO\nRECONFIGURE")
	mismatch()
	off, err := inventory.Inspect(ctx, original, "sqlserver", []string{"dbo"})
	if err != nil || off.Environment.NestedTriggers || off.InventoryHash == r.InventoryHash || !slices.Contains(off.TriggerBlockers(root), "trigger_nesting_disabled") {
		t.Error("server nesting setting not bound")
	}
}
