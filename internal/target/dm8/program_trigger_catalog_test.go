//go:build dm8

package dm8

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/testkit"
)

// These observations are independent of the differential runner and
// of the profile probe. Exercise actual binds through the TLS gateway.
func TestTriggerCatalogDM8(t *testing.T) {
	db := testkit.StartDM8(t)
	db.PreparePrograms(t)
	dsn, root := db.Gateway(t)
	box, _ := db.ProgramURLs(dsn)
	e, err := parseEndpoint(box, root)
	if err != nil {
		t.Fatal("loopback endpoint")
	}
	e.compile, e.refused = new(atomic.Bool), new(atomic.Int32)
	ctx := t.Context()
	c, err := e.lease(ctx)
	if err != nil {
		t.Fatal("sandbox session")
	}
	defer c.Close()
	exec := func(stmt string) {
		t.Helper()
		_, err := c.ExecContext(ctx, stmt)
		if err != nil || e.compile.Swap(false) {
			t.Fatal("fixture DDL", code(err))
		}
	}
	exec(`CREATE TABLE "Base"(ID INT PRIMARY KEY,V INT)`)
	exec(`CREATE TABLE "Audit"(ID INT,OLD_V INT,NEW_V INT)`)
	exec(`CREATE TABLE "Calls"(N INT NOT NULL)`)
	v := sandbox.ViewSpec{TableSpec: sandbox.TableSpec{Name: "V", DDL: `CREATE VIEW "DBARK_SANDBOX"."V" ("ID", "V") AS SELECT T0."ID", T0."V" FROM "Base" T0`},
		Columns: []catalog.Column{{Name: "ID", Type: "int"}, {Name: "V", Type: "int"}}, Tables: []string{"Base"}}
	exec(v.DDL)
	b := &programBox{endpoint: e, conn: c, run: e.session(c)}
	physical := sandbox.Physical{Name: "V", Kind: sandbox.View, Valid: true}
	if err := c.QueryRowContext(ctx, `SELECT OBJECT_ID FROM USER_OBJECTS WHERE OBJECT_NAME='V' AND OBJECT_TYPE='VIEW'`).Scan(&physical.ID); err != nil {
		t.Fatal("view id", code(err))
	}
	hash, err := b.ViewFingerprint(ctx, physical, v)
	if err != nil || hash == "" {
		t.Fatal("sandbox view failed readback", code(err))
	}
	wrong := v
	wrong.DDL += " WHERE 1=0"
	if actual, err := b.ViewFingerprint(ctx, physical, wrong); err == nil && hash == actual {
		t.Error("view DDL drift")
	}
	wrong = v
	wrong.Tables = []string{"Audit"}
	if _, err := b.ViewFingerprint(ctx, physical, wrong); err == nil {
		t.Error("view dependency drift")
	}
	wrong = v
	wrong.Columns = []catalog.Column{{Name: "ID", Type: "bigint"}, {Name: "V", Type: "int"}}
	if _, err := b.ViewFingerprint(ctx, physical, wrong); err == nil {
		t.Error("view projection drift")
	}
	physical.ID++
	if _, err := b.ViewFingerprint(ctx, physical, v); err == nil {
		t.Error("view identity drift")
	}
	physical.ID--
	ddl := `CREATE TRIGGER "RowLog" /*dbark_prog_mark*/ AFTER INSERT OR UPDATE OR DELETE ON "Base" FOR EACH ROW BEGIN
		INSERT INTO "Audit"(ID,OLD_V,NEW_V) VALUES(:NEW.ID,:OLD.V,:NEW.V);
	END;`
	exec(ddl)
	exec(`CREATE TRIGGER "Statement" AFTER INSERT ON "Base" FOR EACH STATEMENT BEGIN INSERT INTO "Calls"(N) VALUES(1); END;`)
	exec(`CREATE TRIGGER "Instead" INSTEAD OF INSERT ON "V" FOR EACH ROW BEGIN INSERT INTO "Base"(ID,V) VALUES(:NEW.ID,:NEW.V); END;`)
	exec(`CREATE TRIGGER "Recur" AFTER INSERT ON "Calls" FOR EACH ROW WHEN (NEW.N<3) BEGIN INSERT INTO "Calls"(N) VALUES(:NEW.N+1); END;`)
	if _, err := c.ExecContext(ctx, `CREATE TRIGGER "Bad" INSTEAD OF INSERT ON "Base" FOR EACH ROW BEGIN NULL; END;`); code(err) != -3019 {
		t.Error("table INSTEAD OF", code(err))
	}
	expect := func(name string, want sandbox.TriggerDetails) {
		t.Helper()
		got, err := triggerDetails(ctx, c, name)
		if err != nil || !reflect.DeepEqual(got, &want) {
			t.Fatalf("trigger metadata %s: %v, code %d", name, got, code(err))
		}
	}
	row := sandbox.TriggerDetails{Table: "Base", Kind: "table", Timing: "after", Level: "row", Events: []string{"delete", "insert", "update"}, Enabled: true}
	expect("RowLog", row)
	expect("Statement", sandbox.TriggerDetails{Table: "Base", Kind: "table", Timing: "after", Level: "statement", Events: []string{"insert"}, Enabled: true})
	expect("Instead", sandbox.TriggerDetails{Table: "V", Kind: "view", Timing: "instead_of", Level: "row", Events: []string{"insert"}, Enabled: true})
	var trig = sandbox.Physical{Name: "RowLog", Kind: sandbox.Trigger, Valid: true}
	if err := c.QueryRowContext(ctx, `SELECT OBJECT_ID FROM USER_OBJECTS WHERE OBJECT_NAME='RowLog' AND OBJECT_TYPE='TRIGGER'`).Scan(&trig.ID); err != nil {
		t.Fatal("trigger id", code(err))
	}
	bind, err := b.Readback(ctx, trig, ddl)
	if err != nil || !reflect.DeepEqual(bind.Trigger, &row) || !bind.SourceStored || !bind.Valid || len(bind.Dependencies) < 2 {
		t.Fatal("trigger readback", code(err))
	}
	if err := b.Drop(ctx, physical); !errors.Is(err, sandbox.ErrDependency) {
		t.Fatal("unregistered cascade")
	}
	var stored string
	if err := c.QueryRowContext(ctx, `SELECT TEXT FROM USER_SOURCE WHERE NAME='RowLog' AND TYPE='TRIG'`).Scan(&stored); err != nil {
		t.Fatal("stored source", code(err))
	}
	before, found := strings.CutSuffix(stored, strings.TrimPrefix(ddl, "CREATE TRIGGER "))
	if !found || !strings.EqualFold(strings.Join(strings.Fields(before), " "), "CREATE OR REPLACE TRIGGER") {
		t.Error("stored source or run mark changed", found, len(before))
	}
	exec(`ALTER TRIGGER "RowLog" COMPILE`)
	exec(`ALTER TRIGGER "RowLog" DISABLE`)
	row.Enabled = false
	expect("RowLog", row)
	db.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_NAME='RowLog' AND OBJECT_TYPE='TRIGGER' AND STATUS='VALID')=1`)
	exec(`ALTER TRIGGER "RowLog" ENABLE`)
	row.Enabled = true
	expect("RowLog", row)
	var n int
	err = c.QueryRowContext(ctx, `SELECT COUNT(DISTINCT REFERENCED_NAME) FROM USER_DEPENDENCIES
		WHERE NAME='RowLog' AND TYPE='TRIGGER' AND REFERENCED_OWNER=USER AND REFERENCED_NAME IN ('Base','Audit')`).Scan(&n)
	if err != nil || n != 2 {
		t.Error("host or side effect missing", code(err))
	}
	affected := func(q string, args ...any) {
		t.Helper()
		var count int
		err := c.QueryRowContext(ctx, "BEGIN "+q+"; SELECT SQL%ROWCOUNT AS N; END;", args...).Scan(&count)
		if err != nil || count != 2 {
			t.Fatal("direct count includes trigger effects or lost a row", code(err))
		}
	}
	affected(`INSERT INTO "Base"(ID,V) VALUES(CAST(? AS INT),CAST(? AS INT)),(CAST(? AS INT),CAST(? AS INT))`, 1, 1, 2, 2)
	affected(`UPDATE "Base" SET V=V+CAST(? AS INT)`, 1)
	db.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_SANDBOX."Audit" WHERE OLD_V+1=NEW_V)=2 AND (SELECT COUNT(*) FROM DBARK_SANDBOX."Calls")=3`)
	affected(`INSERT INTO "V"(ID,V) VALUES(CAST(? AS INT),CAST(? AS INT)),(CAST(? AS INT),CAST(? AS INT))`, 3, 3, 4, 4)
	db.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_SANDBOX."Base")=4 AND (SELECT COUNT(*) FROM DBARK_SANDBOX."Audit")=6 AND (SELECT COUNT(*) FROM DBARK_SANDBOX."Calls")=9`)
	checkTriggerDML(t, b)
	exec(`TRUNCATE TABLE "Calls"`)
	exec(`CREATE GLOBAL TEMPORARY TABLE "MARKER39" (N INT NOT NULL) ON COMMIT PRESERVE ROWS`)
	exec(`TRUNCATE TABLE "Base"`)
	expect("RowLog", row)
	exec(`DROP TRIGGER "Instead"`)
	exec(strings.Replace(v.DDL, "CREATE VIEW", "CREATE OR REPLACE VIEW", 1) + " WHERE 1=0")
	if err := c.QueryRowContext(ctx, `SELECT OBJECT_ID FROM USER_OBJECTS WHERE OBJECT_NAME='V' AND OBJECT_TYPE='VIEW'`).Scan(&physical.ID); err != nil {
		t.Fatal("replaced view id", code(err))
	}
	if actual, err := b.ViewFingerprint(ctx, physical, v); err != nil || actual == hash {
		t.Error("server-side view text drift not fingerprinted", code(err))
	}
	checkTriggerTrial(t, b)
}

func checkTriggerDML(t *testing.T, b *programBox) {
	t.Helper()
	ctx := t.Context()
	tx, err := b.conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("DML transaction", code(err))
	}
	defer tx.Rollback()
	field := func(name string, n int) difftest.Field {
		return difftest.Field{Source: name, Target: name, Type: "INT", Column: catalog.Column{Name: name, Ordinal: n, Type: "int", MaxBytes: 4, Precision: 10, Nullable: true}}
	}
	tr := &difftest.Trigger{Parent: difftest.Table{StableID: "view", Target: "V", Columns: []difftest.Field{field("ID", 1), field("V", 2)}}, Events: []string{"insert", "update", "delete"}}
	trial := &programTrial{box: b}
	run := func(d difftest.DML, want int64) {
		t.Helper()
		if n, err := trial.triggerDML(ctx, tx, tr, d); err != nil || n != want {
			t.Fatal("measured DML", n, code(err), errors.Is(err, difftest.ErrDML))
		}
	}
	run(difftest.DML{Op: "insert", Rows: [][]any{{int64(5), nil}, {int64(6), nil}}, Affected: 2}, 2)
	tr.Parent.Target = "Base"
	d := difftest.DML{Op: "update", Set: []difftest.Assignment{{Column: 1, Value: int64(8)}}, Where: []difftest.Assignment{{Column: 1, Value: nil}}, Affected: 99}
	run(d, 2)
	run(d, 0)
	run(difftest.DML{Op: "delete", Where: []difftest.Assignment{{Column: 1, Value: int64(8)}}}, 2)
	d.Set[0].Value = "not-an-int"
	if _, err := trial.triggerDML(ctx, tx, tr, d); !errors.Is(err, difftest.ErrDML) {
		t.Fatal("input conversion classified as trigger failure")
	}
}

func checkTriggerTrial(t *testing.T, b *programBox) {
	t.Helper()
	ctx := t.Context()
	var id int64
	if err := b.conn.QueryRowContext(ctx, `SELECT OBJECT_ID FROM USER_OBJECTS WHERE OBJECT_NAME='Recur' AND OBJECT_TYPE='TRIGGER'`).Scan(&id); err != nil {
		t.Fatal("recursive trigger id", code(err))
	}
	o := difftest.Table{StableID: "calls", Target: "Calls", Columns: []difftest.Field{{Source: "N", Target: "N", Type: "INT", Column: catalog.Column{Name: "N", Ordinal: 1, Type: "int", MaxBytes: 4, Precision: 10}}}}
	tr := &difftest.Trigger{Parent: o, Timing: "after", Level: "statement", Events: []string{"insert"}, Marker: "MARKER39",
		Chain: []difftest.TriggerBinding{{StableID: "recursive", TableID: o.StableID, PhysicalID: id, Target: "Recur", Table: o.Target, Timing: "after", Events: []string{"insert"}}}}
	k := &difftest.Contract{StableID: "recursive", Target: "Recur", Trigger: tr, Tables: []difftest.Table{o}}
	trial := &programTrial{box: b, contract: k}
	if err := trial.Begin(ctx); err != nil {
		t.Fatal("trial", code(err))
	}
	call := difftest.Call{Rows: [][][]any{{{int64(1)}}}, DML: []difftest.DML{{Op: "insert", Rows: [][]any{{int64(1)}, {int64(1)}}, Affected: 2}}}
	// The second seed fails after the first one has been inserted with
	// Recur temporarily disabled. Require a clean new session and the
	// original active trigger before the next independent call.
	first := b.conn
	var err error
	if b.id, err = identity(ctx, b.conn, b.user); err != nil {
		t.Fatal("cannot establish sandbox identity", code(err))
	}
	defer b.Close()
	bad := call
	bad.Rows = [][][]any{{{int64(1)}, {nil}}}
	if out, err := trial.Run(ctx, bad); err != nil || out.Setup == nil || len(out.Results) != 0 || b.conn == first {
		t.Fatal("unproven recovery from a failed seed", code(err))
	}
	if err := trial.End(ctx); err != nil {
		t.Fatal("failed seed left the trigger suspended or a dirty table", code(err))
	}
	for range 2 {
		out, err := trial.Run(ctx, call)
		if err != nil || out.Setup != nil || len(out.Results) != 1 || out.Results[0].Procedure == nil || out.Results[0].Failure != nil {
			var diag *sandbox.Diagnostic
			num := ""
			if errors.As(err, &diag) {
				num = diag.Code
			}
			t.Fatal("call", code(err), num, errors.Is(err, sandbox.ErrNotCompiled), out.Setup != nil)
		}
		e := out.Results[0].Procedure
		if e.Transaction != difftest.Open || len(e.Before) != 1 || e.Before[0].Count != 1 || !slices.Equal(e.Affected, []int64{2}) || e.After[0].Count != 7 || !slices.Equal(e.Before, e.Durable) {
			t.Fatal("uncontrolled activation")
		}
	}
	if err := trial.End(ctx); err != nil {
		t.Fatal("dirty session", code(err))
	}
	tr.Chain[0].PhysicalID++
	if trial.Begin(ctx) == nil {
		t.Error("wrong physical id")
	}
	tr.Chain[0].PhysicalID--
	k.Trigger = nil
	if trial.Begin(ctx) == nil {
		t.Error("unrelated trigger could run during fixture load")
	}
}
