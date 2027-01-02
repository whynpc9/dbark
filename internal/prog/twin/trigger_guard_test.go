package twin

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/sqlcall"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

const triggerSchema = `CREATE TABLE dbo.Lines(id int PRIMARY KEY, qty int NULL)
CREATE TABLE dbo.Events(id int, old_qty int, new_qty int)
CREATE TABLE dbo.Stats(id int)
CREATE TABLE dbo.Trace(id int, depth int)
CREATE TABLE dbo.Invoices(id int PRIMARY KEY, qty int)
CREATE TABLE dbo.Postings(id int PRIMARY KEY, qty int)
GO
CREATE TRIGGER dbo.tr_post ON dbo.Invoices AFTER INSERT, UPDATE AS BEGIN
 SET NOCOUNT ON;
 INSERT dbo.Postings(id,qty) SELECT id,qty FROM inserted;
END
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
	for _, name := range []string{"tr_lines", "tr_events", "tr_trace", "tr_view", "tr_table", "tr_unsafe", "tr_post"} {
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
	t.Run("measured DML", func(t *testing.T) { checkTriggerDML(t, lab) })
	t.Run("incomplete stream", func(t *testing.T) { checkTriggerStream(t, lab) })
	t.Run("recursive trial", func(t *testing.T) { checkTriggerSession(t, original, lab, r.Inventory, recur) })
	t.Run("duplicate audit key", func(t *testing.T) { checkTriggerConstraint(t, original, lab, r.Inventory, get("tr_post")) })
	t.Run("transition names", func(t *testing.T) { checkTransitions(t, server) })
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

// Only the disposable twin executes DML. Prove that counts describe the
// original statement even with a view, nested writes or recursion.
func checkTriggerDML(t *testing.T, db *sql.DB) {
	ctx := t.Context()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal("twin connection")
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, sqlcall.Settings+"; BEGIN TRANSACTION"); err != nil {
		t.Fatal("settings")
	}
	defer c.ExecContext(ctx, "IF @@TRANCOUNT>0 ROLLBACK")
	s := Session{conn: c}
	field := func(name string, n int) difftest.Field {
		return difftest.Field{Source: name, Column: catalog.Column{Name: name, Ordinal: n, Type: "int", MaxBytes: 4, Precision: 10, Nullable: true}}
	}
	tr := &difftest.Trigger{Parent: difftest.Table{StableID: "view", Schema: "dbo", Name: "LineView", Columns: []difftest.Field{field("id", 1), field("qty", 2)}}, Events: []string{"insert", "update"}}
	run := func(d difftest.DML, want int64) {
		t.Helper()
		if n, err := s.triggerDML(ctx, tr, d); err != nil || n != want {
			t.Fatal("unexpected DML result", n, errors.Is(err, difftest.ErrDML), errors.Is(err, source.ErrWarning))
		}
	}
	run(difftest.DML{Op: "insert", Rows: [][]any{{int64(1), int64(2)}, {int64(2), nil}}, Affected: 2}, 2)
	tr.Parent.Name = "Lines"
	d := difftest.DML{Op: "update", Set: []difftest.Assignment{{Column: 1, Value: int64(8)}}, All: true, Affected: 99}
	run(d, 2)
	d.All = false
	d.Where = []difftest.Assignment{{Column: 1, Value: nil}}
	run(d, 0)
	tr.Parent.Name = "Trace"
	tr.Parent.Columns[1] = field("depth", 2)
	run(difftest.DML{Op: "insert", Rows: [][]any{{int64(3), int64(1)}, {int64(4), int64(1)}}, Affected: 2}, 2)
	var a, b, n int
	if c.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM dbo.Events WHERE new_qty=8),(SELECT COUNT(*) FROM dbo.Stats),(SELECT COUNT(*) FROM dbo.Trace)").Scan(&a, &b, &n) != nil || a != 2 || b != 2 || n != 6 {
		t.Fatal("missing effects")
	}
	tr.Parent.Name = "Lines"
	tr.Parent.Columns[1] = field("qty", 2)
	d.Set[0].Value = "not-an-int"
	if _, err := s.triggerDML(ctx, tr, d); !errors.Is(err, difftest.ErrDML) {
		t.Fatal("conversion treated as a trigger error")
	}
}

func beginTriggerTrial(t *testing.T, original, lab *sql.DB, inv inventory.Inventory, tr inventory.Object, other ...string) *Session {
	t.Helper()
	ctx := t.Context()
	data, err := catalog.InspectSQLServer(ctx, original, []string{"dbo"}, nil)
	if err != nil || !data.Complete {
		t.Fatal("source metadata", data.Gaps)
	}
	i := slices.IndexFunc(data.Objects, func(o catalog.Object) bool { return o.StableID == tr.Trigger.TableID })
	if i < 0 {
		t.Fatal("missing parent")
	}
	host := data.Objects[i]
	objects := []catalog.Object{host}
	for _, name := range other {
		i := slices.IndexFunc(data.Objects, func(o catalog.Object) bool { return o.Kind == "table" && o.Schema == "dbo" && o.Name == name })
		if i < 0 {
			t.Fatal("missing observed table", name)
		}
		objects = append(objects, data.Objects[i])
	}
	var tables []difftest.Table
	for _, o := range objects {
		table := difftest.Table{StableID: o.StableID, Schema: o.Schema, Name: o.Name, Target: o.Name}
		for _, col := range o.Columns {
			table.Columns = append(table.Columns, difftest.Field{Source: col.Name, Column: col, Type: "INT", Target: col.Name})
		}
		tables = append(tables, table)
	}
	a, _, err := identify(ctx, original)
	if err != nil {
		t.Fatal("source identity")
	}
	b, _, err := identify(ctx, lab)
	if err != nil {
		t.Fatal("twin identity")
	}
	c, err := lab.Conn(ctx)
	if err != nil {
		t.Fatal("twin session")
	}
	t.Cleanup(func() { c.Close() })
	binding := difftest.TriggerBinding{StableID: tr.StableID, Target: tr.Name, Table: host.Name, TableID: host.StableID, Timing: tr.Trigger.Timing, Events: tr.Trigger.Events}
	k := &difftest.Contract{StableID: tr.StableID, Tables: tables, Target: tr.Name, Trigger: &difftest.Trigger{Parent: tables[0], Timing: tr.Trigger.Timing, Level: "statement", Events: tr.Trigger.Events, Chain: []difftest.TriggerBinding{binding}}}
	s := Session{db: lab, conn: c, root: &workspace.Root{Inventory: inv}, reg: Registration{Source: a, Twin: b}, contract: k, expected: Expected{Inventory: inv, Tables: objects, Routines: []inventory.Object{tr}}}
	if s.check(ctx) != nil {
		t.Fatal("unexpected identity")
	}
	if err := s.Begin(ctx); err != nil {
		t.Fatal("begin", err)
	}
	return &s
}

func checkTriggerSession(t *testing.T, original, lab *sql.DB, inv inventory.Inventory, tr inventory.Object) {
	ctx := t.Context()
	s := beginTriggerTrial(t, original, lab, inv, tr)
	c := s.conn
	call := difftest.Call{Rows: [][][]any{{{int64(1), int64(1)}}}, DML: []difftest.DML{{Op: "insert", Rows: [][]any{{int64(2), int64(1)}, {int64(3), int64(1)}}, Affected: 2}}}
	for range 2 {
		out, err := s.Run(ctx, call)
		if err != nil || out.Setup != nil || len(out.Results) != 1 || out.Results[0].Procedure == nil || out.Results[0].Failure != nil {
			t.Fatal("call", err, out.Setup != nil)
		}
		e := out.Results[0].Procedure
		if e.Transaction != difftest.Open || len(e.Before) != 1 || e.Before[0].Count != 1 || !slices.Equal(e.Affected, []int64{2}) || e.After[0].Count != 7 || !slices.Equal(e.Before, e.Durable) {
			t.Fatal("uncontrolled activation")
		}
	}
	if err := s.End(ctx); err != nil {
		t.Fatal("reset", err)
	}
	if _, err := c.ExecContext(ctx, "CREATE TRIGGER dbo.extra ON dbo.Trace AFTER UPDATE AS RETURN"); err != nil {
		t.Fatal("extra trigger")
	}
	if !errors.Is(s.Begin(ctx), ErrTrigger) {
		t.Error("extra active trigger allowed")
	}
	if _, err := c.ExecContext(ctx, "DROP TRIGGER dbo.extra"); err != nil {
		t.Fatal("remove extra trigger")
	}
}

// The primary keys at the host are distinct. The trigger's set-based
// write collides with a committed fixture row in its audit table.
func checkTriggerConstraint(t *testing.T, original, lab *sql.DB, inv inventory.Inventory, tr inventory.Object) {
	ctx := t.Context()
	s := beginTriggerTrial(t, original, lab, inv, tr, "Postings")
	batch := [][]any{{int64(1), int64(4)}, {int64(2), int64(7)}}
	log := [][]any{{int64(2), int64(99)}}
	insert := difftest.DML{Op: "insert", Rows: batch, Affected: 2}
	update := difftest.DML{Op: "update", Set: []difftest.Assignment{{Column: 1, Value: int64(5)}}, All: true, Affected: 2}
	earlier := difftest.DML{Op: "insert", Rows: [][]any{{int64(3), int64(2)}}, Affected: 1}
	for _, trial := range []struct {
		name      string
		host      [][]any
		batch     []difftest.DML
		completed []int64
	}{
		{"insert", nil, []difftest.DML{insert}, nil},
		{"update", batch, []difftest.DML{update}, nil},
		{"prior statement", nil, []difftest.DML{earlier, insert}, []int64{1}},
	} {
		t.Run(trial.name, func(t *testing.T) {
			call := difftest.Call{Rows: [][][]any{trial.host, log}, DML: trial.batch}
			for range difftest.Repetitions {
				out, err := s.Run(ctx, call)
				if err != nil || out.Setup != nil || len(out.Results) != 1 || out.Results[0].Procedure == nil {
					t.Fatal("incomplete trigger trial", err != nil, out.Setup != nil)
				}
				r := out.Results[0]
				e := r.Procedure
				if r.Invalid || r.Failure == nil || r.Failure.Category != difftest.Constraint || r.Failure.Code != "2627" {
					t.Fatal("unclassified duplicate key", r.Invalid, r.Failure == nil, e.Transaction)
				}
				if e.Transaction != difftest.RolledBack || len(e.Before) != 2 || e.Before[0].Count != int64(len(trial.host)) || e.Before[1].Count != 1 ||
					!slices.Equal(e.Affected, trial.completed) || !slices.Equal(e.Before, e.After) || !slices.Equal(e.Before, e.Durable) {
					t.Fatal("lost trigger rollback or statement count", e.Transaction, e.Affected)
				}
			}
		})
	}
	if err := s.End(ctx); err != nil {
		t.Fatal("dirty twin")
	}
}
