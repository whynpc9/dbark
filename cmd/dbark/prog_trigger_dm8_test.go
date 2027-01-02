//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/verify"
)

// The original rows are inserted before any trigger exists. Afterwards
// only the restored, independently registered twin runs the source DML.
const triggerSchema39 = `SET QUOTED_IDENTIFIER ON
SET ANSI_NULLS ON
GO
ALTER DATABASE prog35 SET RECURSIVE_TRIGGERS ON
GO
CREATE TABLE dbo.Ledger(id int NOT NULL PRIMARY KEY,qty int NOT NULL)
CREATE TABLE dbo.Lines(id int NOT NULL PRIMARY KEY,qty int NULL)
CREATE TABLE dbo.Events(id int NOT NULL PRIMARY KEY,old_qty int NULL,new_qty int NULL)
CREATE TABLE dbo.Totals(id int NOT NULL PRIMARY KEY,n int NOT NULL)
CREATE TABLE dbo.Imports(id int NOT NULL PRIMARY KEY)
CREATE TABLE dbo.Counters(id int NOT NULL PRIMARY KEY,n int NOT NULL)
CREATE TABLE dbo.Imported(id int NOT NULL PRIMARY KEY,qty int NULL)
CREATE TABLE dbo.Trace(id int NOT NULL PRIMARY KEY,depth int NOT NULL)
INSERT dbo.Lines(id,qty) VALUES(7,71),(9,NULL)
INSERT dbo.Totals(id,n) VALUES(1,42)
GO
CREATE VIEW dbo.Intake AS SELECT id,qty FROM dbo.Imported
GO
CREATE PROCEDURE dbo.p_count AS
BEGIN
 UPDATE dbo.Ledger SET qty=qty WHERE id<=2;
END
GO
CREATE TRIGGER dbo.tr_count ON dbo.Events AFTER INSERT AS
 UPDATE dbo.Totals SET n=n+(SELECT COUNT(*) FROM inserted) WHERE id=1;
GO
CREATE TRIGGER dbo.tr_lines ON dbo.Lines AFTER UPDATE AS BEGIN
 SET NOCOUNT ON;
 INSERT dbo.Events(id,old_qty,new_qty) SELECT i.id,d.qty,i.qty FROM inserted i JOIN deleted d ON d.id=i.id;
END
GO
CREATE TRIGGER dbo.tr_statement ON dbo.Imports AFTER INSERT, DELETE AS
 UPDATE dbo.Counters SET n=n+1 WHERE id=1;
GO
CREATE TRIGGER dbo.tr_intake ON dbo.Intake INSTEAD OF INSERT AS
 INSERT dbo.Imported(id,qty) SELECT id,qty+1 FROM inserted;
GO
CREATE TRIGGER dbo.tr_recursive ON dbo.Trace AFTER INSERT AS BEGIN
 IF EXISTS(SELECT 1 FROM inserted WHERE depth<3)
 INSERT dbo.Trace(id,depth) SELECT id+10,depth+1 FROM inserted WHERE depth<3;
END
GO
`

type triggerScenario struct {
	name, target string
	cases        []corpusCase
	mutants      [][3]string
}

var triggerCases39 = []triggerScenario{
	{"dbo.tr_count", `CREATE TRIGGER "tr_count" AFTER INSERT ON "Events" FOR EACH ROW BEGIN
 UPDATE "Totals" SET "n"="n"+1 WHERE "id"=1;
END;`, []corpusCase{
		{"several", `fixture: {dbo.Totals: [{id: 1, n: 4}], dbo.Events: [{id: 0, old_qty: null, new_qty: 7}]}
call: {dml: {op: insert, table: dbo.Events, rows: [{id: 1, old_qty: 2, new_qty: 3}, {id: 2, old_qty: null, new_qty: 9}], affected: 2}}
observe: {tables: [dbo.Totals, dbo.Events], error: true}`},
	}, [][3]string{{"row_to_statement", "FOR EACH ROW", "FOR EACH STATEMENT"}}},
	{"dbo.tr_lines", `CREATE TRIGGER "tr_lines" AFTER UPDATE ON "Lines" FOR EACH ROW BEGIN
 INSERT INTO "Events"("id","old_qty","new_qty") VALUES(:NEW."id",:OLD."qty",:NEW."qty");
END;`, []corpusCase{
		{"several", `fixture: {dbo.Lines: [{id: 1, qty: 2}, {id: 2, qty: null}], dbo.Totals: [{id: 1, n: 4}]}
call: {dml: {op: update, table: dbo.Lines, set: {qty: 8}, all: true, affected: 2}}
observe: {tables: [dbo.Lines, dbo.Events, dbo.Totals], error: true}`},
		{"none", `fixture: {dbo.Lines: [{id: 1, qty: 2}], dbo.Totals: [{id: 1, n: 4}]}
call: {dml: {op: update, table: dbo.Lines, set: {qty: 8}, where: {qty: null}, affected: 0}}
observe: {tables: true, error: true}`},
	}, [][3]string{
		{"miss_row", "ROW BEGIN", `ROW WHEN (NEW."id"=1) BEGIN`},
		{"swap_old", `:OLD."qty"`, `:NEW."qty"`},
		{"raise", "ROW BEGIN", `ROW BEGIN IF :NEW."id"=2 THEN RAISE_APPLICATION_ERROR(-20001,'NEVER_LOG_39'); END IF;`},
	}},
	{"dbo.tr_statement", `CREATE TRIGGER "tr_statement" AFTER INSERT OR DELETE ON "Imports" FOR EACH STATEMENT BEGIN
 UPDATE "Counters" SET "n"="n"+1 WHERE "id"=1;
END;`, []corpusCase{
		{"batch", `fixture: {dbo.Counters: [{id: 1, n: 0}]}
call:
  dml:
  - {op: insert, table: dbo.Imports, rows: [{id: 1}, {id: 2}], affected: 2}
  - {op: delete, table: dbo.Imports, where: {id: 99}, affected: 0}
  - {op: delete, table: dbo.Imports, all: true, affected: 2}
observe: {tables: true, error: true}`},
	}, [][3]string{{"statement_to_row", "FOR EACH STATEMENT", "FOR EACH ROW"}}},
	{"dbo.tr_intake", `CREATE TRIGGER "tr_intake" INSTEAD OF INSERT ON "Intake" FOR EACH ROW BEGIN
 INSERT INTO "Imported"("id","qty") VALUES(:NEW."id",:NEW."qty"+1);
END;`, []corpusCase{
		{"view", `call: {dml: {op: insert, table: dbo.Intake, rows: [{id: 1, qty: 2}, {id: 2, qty: null}], affected: 2}}
observe: {tables: [dbo.Imported], error: true}`},
	}, [][3]string{{"wrong_instead", `:NEW."qty"+1`, `:NEW."qty"`}}},
	{"dbo.tr_recursive", `CREATE TRIGGER "tr_recursive" AFTER INSERT ON "Trace" FOR EACH ROW WHEN (NEW."depth"<3) BEGIN
 INSERT INTO "Trace"("id","depth") VALUES(:NEW."id"+10,:NEW."depth"+1);
END;`, []corpusCase{
		{"recur", `fixture: {dbo.Trace: [{id: 9, depth: 1}]}
call: {dml: {op: insert, table: dbo.Trace, rows: [{id: 1, depth: 1}, {id: 2, depth: 2}], affected: 2}}
observe: {tables: true, error: true}
covers: [$0]`},
		{"stop", `call: {dml: {op: insert, table: dbo.Trace, rows: [{id: 1, depth: 3}], affected: 1}}
observe: {tables: true, error: true}
covers: [$1]`},
	}, [][3]string{{"shallow_recursion", "<3", "<2"}}},
}

func TestTriggerProgramsSQLServerDM8(t *testing.T) {
	base, _, _ := strings.Cut(progSource, "CREATE FUNCTION dbo.fn_total")
	objects := []string{netName, "dbo.p_count"}
	for _, z := range triggerCases39 {
		objects = append(objects, z.name)
	}
	f := programSetupObjects(t, programSetupSpec{source: base + triggerSchema39, tables: 9, exclusions: 9, twin: true, objects: objects})
	p := f.data.plan
	if p.DeferredTriggers == nil || len(p.DeferredTriggers.Items) != len(triggerCases39) || len(p.Views()) != 1 {
		t.Fatal("unproved deferrals")
	}
	f.db.SQL(t, "USE twin35\nGO\nTRUNCATE TABLE dbo.Lines\nTRUNCATE TABLE dbo.Totals")
	for _, z := range triggerCases39 {
		f.triggerScenario(t, z)
	}
	f.db.SQL(t, `USE prog35
GO
IF (SELECT COUNT(*) FROM dbo.Lines)<>2 OR (SELECT n FROM dbo.Totals WHERE id=1)<>42 OR EXISTS(SELECT 1 FROM dbo.Events)
 OR EXISTS(SELECT 1 FROM dbo.Trace) OR EXISTS(SELECT 1 FROM dbo.Imported) THROW 51000,'unexpected original DML',1;
GO
USE twin35
GO
IF EXISTS(SELECT 1 FROM dbo.Lines) OR EXISTS(SELECT 1 FROM dbo.Totals) OR EXISTS(SELECT 1 FROM dbo.Imported) OR EXISTS(SELECT 1 FROM dbo.Trace)
 OR EXISTS(SELECT 1 FROM dbo.Events) OR EXISTS(SELECT 1 FROM dbo.Counters) OR EXISTS(SELECT 1 FROM dbo.Imports) THROW 51000,'dirty twin',1;
GO`)
	f.compile(t, netName, goodNet)
	f.a.Write(t, netName, "tests/cases.yaml", suiteText(netName, f.branches(t, netName), corpus[0].cases))
	f.test(t, 0, netName)
	f.operator(t, 0, f.signArgs(netName, f.review(t, netName))...)
	const proc = "dbo.p_count"
	f.compile(t, proc, goodCount)
	f.a.Write(t, proc, "tests/cases.yaml", procedureSuite(t, f.diffRun, proc, procCases[3].cases))
	f.test(t, 0, proc)
	f.operator(t, 0, f.signArgs(proc, f.review(t, proc))...)
	f.triggerDeploy(t)
}

func (f *programFixture) triggerScenario(t *testing.T, z triggerScenario) {
	t.Helper()
	obj := z.name
	t.Log("compile and measure", obj)
	text := strings.Replace(suiteText(obj, f.branches(t, obj), z.cases), "format_version: 1", "format_version: 3", 1)
	for i, m := range z.mutants {
		rewrite := strings.Replace(z.target, m[1], m[2], 1)
		if rewrite == z.target {
			t.Fatal("empty mutation")
		}
		f.compile(t, obj, rewrite)
		if i == 0 {
			if obj == "dbo.tr_count" {
				f.operator(t, 7, "review", obj, "--compiled-only")
				confirmConsent(t, f.diffRun, obj, 3, "未经差分测试 [dbo].[tr_count]\n", "--compiled-only")
			}
			f.a.Write(t, obj, "tests/cases.yaml", text)
		}
		got := f.test(t, 6, obj)
		want := "table_state_differs"
		if m[0] == "raise" {
			want = "target_raised_error"
		}
		if got.reason(z.cases[0].name) != "differ "+want || f.triggerReport(t, obj).Verifiable() {
			t.Fatal("mutation was not distinguished", m[0], got.Reasons, got.Cases)
		}
		t.Log("killed", m[0], want)
	}
	f.compile(t, obj, z.target)
	if obj == "dbo.tr_count" {
		duplicate := strings.Replace(text, "{id: 2, old_qty: null", "{id: 1, old_qty: null", 1)
		f.a.Write(t, obj, "tests/cases.yaml", duplicate)
		got := f.test(t, 6, obj)
		r := f.triggerReport(t, obj)
		if len(r.Cases) != 1 || !slices.Contains(got.Reasons, "multirow_dml_required") || r.Verifiable() || len(r.Cases[0].Executed) > 0 {
			t.Fatal("a failed multi-row insert satisfied coverage", got)
		}
		for _, side := range [][]difftest.Observed{r.Cases[0].Source, r.Cases[0].Target} {
			if len(side) != difftest.Repetitions || side[0].Category != difftest.Constraint || side[0].Effects == nil {
				t.Fatal("missing constraint failure or table state", got)
			}
		}
		f.a.Write(t, obj, "tests/cases.yaml", text)
	}
	if obj == "dbo.tr_lines" {
		f.rejectTriggerClaims(t, obj, text)
	}
	if obj == "dbo.tr_lines" || obj == "dbo.tr_intake" {
		f.rejectTriggerConflict(t, obj, text)
	}
	f.test(t, 0, obj)
	if r := f.triggerReport(t, obj); !r.Verifiable() || r.Trigger == nil || len(r.Cases) != len(z.cases) ||
		len(r.Cases[0].Executed) == 0 || r.Cases[0].Executed[0].Affected != 2 || r.Withheld {
		t.Fatal("missing measured trigger evidence")
	}
	d := f.review(t, obj)
	if d.Binding.VerificationMode != disposition.Tested || d.Test.Trigger == nil || d.Compile.Readback.Trigger == nil || !d.Compile.Readback.Trigger.Enabled || d.Test.Cases[0].Executed[0].Affected != 2 {
		t.Fatal("trigger approval evidence")
	}
	args := f.signArgs(obj, d)
	if obj == "dbo.tr_count" {
		for _, side := range []string{"both", "source"} {
			f.operator(t, 7, "test", obj, "--config", "migration.yaml", "--production-readonly", "--side", side)
		}
		f.operator(t, 7, append(args, "--production-readonly")...)
		f.dm.Admin(t, `ALTER TRIGGER DBARK_SANDBOX."tr_count" DISABLE;`)
		if out := f.operator(t, 3, args...); !strings.Contains(out.Stderr, "sandbox does not hold this compiled object") {
			t.Fatal("inactive trigger did not invalidate approval replay")
		}
		f.dm.Admin(t, `ALTER TRIGGER DBARK_SANDBOX."tr_count" ENABLE;`)
	}
	f.operator(t, 0, args...)
	f.expectState(t, obj, "approved", deploy.Blocked)
}

func (f *programFixture) rejectTriggerConflict(t *testing.T, obj, text string) {
	t.Helper()
	const initial = "fixture: {dbo.Lines: [{id: 1, qty: 2}, {id: 2, qty: null}], dbo.Events: [{id: 2, old_qty: 6, new_qty: 7}], dbo.Totals: [{id: 1, n: 4}]}\n"
	const update = "{op: update, table: dbo.Lines, set: {qty: 8}, "
	const observe = "\nobserve: {tables: true, error: true}"
	cases := []corpusCase{
		{"conflict", initial + "call: {dml: " + update + "all: true, affected: 2}}" + observe},
		{"prior", initial + "call: {dml: [" + update + "where: {id: 1}, affected: 1}, " + update + "where: {id: 2}, affected: 1}]}" + observe},
	}
	if obj == "dbo.tr_intake" {
		cases = []corpusCase{{"conflict", "fixture: {dbo.Imported: [{id: 2, qty: 5}]}\ncall: {dml: {op: insert, table: dbo.Intake, rows: [{id: 1, qty: 8}, {id: 2, qty: null}], affected: 2}}" + observe}}
	}
	bad := strings.Replace(suiteText(obj, nil, cases), "format_version: 1", "format_version: 3", 1)
	f.a.Write(t, obj, "tests/cases.yaml", bad)
	f.test(t, 6, obj)
	r := f.triggerReport(t, obj)
	tables := 3
	if obj == "dbo.tr_intake" {
		tables = 1
	}
	if r.Verifiable() || len(r.Cases) != len(cases) || r.Trigger == nil || len(r.Trigger.Tables) != tables {
		t.Fatal("missing failed trigger diagnostics")
	}
	for _, k := range r.Cases {
		want := "transaction_differs"
		var completed []int64
		if k.Name == "prior" {
			want = "partial_writes_differ"
			completed = []int64{1}
		}
		if k.Verdict != difftest.Differ || k.Reason != want || len(k.Executed) > 0 {
			t.Fatal("failed trigger write passed or supplied coverage", k.Name, k.Verdict, k.Reason)
		}
		for side, observations := range [][]difftest.Observed{k.Source, k.Target} {
			if len(observations) != difftest.Repetitions {
				t.Fatal("incomplete constraint trial")
			}
			source := side == 0
			partial := !source && k.Name == "prior"
			state := difftest.Open
			if source {
				state = difftest.RolledBack
			}
			for _, o := range observations {
				e := o.Effects
				if o.Kind != "error" || o.Category != difftest.Constraint || e == nil || e.Transaction != state ||
					e.RolledBack != source || e.PartialWrites != partial || e.DurableWrites || !slices.Equal(e.Affected, completed) ||
					len(e.Initial) != tables || len(e.Tables) != tables || !slices.Equal(e.Initial, e.Durable) {
					t.Fatal("lost constraint, transaction or rollback evidence", k.Name, side)
				}
				// Only DM8 retains the first update until the outer rollback.
				// It changes Lines, Events and the nested counter in Totals.
				for i, before := range e.Initial {
					if (before != e.Tables[i]) != partial {
						t.Fatal("unexpected partial table state", k.Name, side, i)
					}
				}
			}
		}
		t.Log("observed", obj, k.Name, want)
	}
	f.a.Write(t, obj, "tests/cases.yaml", text)
}

func (f *programFixture) rejectTriggerClaims(t *testing.T, obj, text string) {
	t.Helper()
	run := func(before, after string) diffResult {
		t.Helper()
		bad := strings.Replace(text, before, after, 1)
		if bad == text {
			t.Fatal("empty case mutation")
		}
		f.a.Write(t, obj, "tests/cases.yaml", bad)
		return f.test(t, 6, obj)
	}
	if got := run("dbo.Events, dbo.Totals]", "dbo.Events]"); !slices.Contains(got.Reasons, "invalid_suite") || len(got.Cases) != 0 {
		t.Fatal("unobserved nested effect", got)
	}
	if got := run("affected: 2", "affected: 99"); len(got.Cases) == 0 || got.Cases[0].Reason != "source_affected_rows_differ" {
		t.Fatal("declared number used instead of direct row count", got)
	}
	const op = "{op: update, table: dbo.Lines, set: {qty: 8}, "
	if got := run(op+"all: true, affected: 2}", "["+op+"where: {id: 1}, affected: 1}, "+op+"where: {id: 2}, affected: 1}]"); !slices.Contains(got.Reasons, "multirow_dml_required") || len(got.Cases) == 0 || got.Cases[0].Verdict != "equal" {
		t.Fatal("two single-row updates counted as one batch", got)
	}
	f.a.Write(t, obj, "tests/cases.yaml", text)
}

func (f *programFixture) triggerDeploy(t *testing.T) {
	t.Helper()
	v := f.run(t, 0, "bundle", "--trusted-signer", f.signer)
	raw := []byte(readFile(t, f.data.file("prog/prog-plan.json")))
	f.data.safe(t, string(raw))
	if artifact.Decode(raw, &f.plan) != nil || f.plan.Hash != v["prog_plan_hash"] || f.plan.PlanHash != f.hash || f.plan.Check(raw, f.plan.Hash) != nil || len(f.plan.Units) != 7 {
		t.Fatal("invalid trigger deployment plan")
	}
	order := f.plan.Ordered()
	if order[0].Kind != inventory.ScalarFunction || order[1].Kind != inventory.Procedure || order[6].Name != "tr_lines" {
		t.Fatal("wrong deployment order")
	}
	counted := slices.IndexFunc(order, func(u deploy.Unit) bool { return u.Name == "tr_count" })
	if counted < 2 || !slices.Equal(order[6].Needs, []string{order[counted].StableID}) {
		t.Fatal("implicit firing edge missing")
	}
	for _, u := range order[2:] {
		if u.Kind != inventory.Trigger || !u.Trigger.Valid() || !f.data.plan.TriggerDeferred(u.StableID, u.Trigger.TableID) {
			t.Fatal("unbound trigger")
		}
	}
	f.loadData(t)
	args := f.deployment()
	f.operator(t, 3, args...)
	baseline := f.data.verify(t, 0)
	if !baseline.ReadyForCutover || baseline.Programmability != nil {
		t.Fatal("data-only full verification")
	}
	f.dm.Admin(t, grantPrograms)
	f.operator(t, 3, args...)
	f.dm.Admin(t, `GRANT CREATE TRIGGER TO DBARK_PROBE;
CREATE TABLE DBARK_BUSINESS.PROGRAM_IDS(NAME VARCHAR(128),INITIAL_ID BIGINT);`)
	for _, u := range order[2:] {
		f.pauseAt(t, "before_prog_create_"+u.StableID, nil, -1)
		f.assertNotReady(t)
		f.pauseAt(t, "after_prog_create_"+u.StableID, nil, -1)
		f.assertNotReady(t)
		f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='`+u.Name+`' AND OBJECT_TYPE='TRIGGER' AND STATUS='VALID')
		AND EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+u.StableID+`' AND STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL)`)
		f.dm.Admin(t, `INSERT INTO DBARK_BUSINESS.PROGRAM_IDS SELECT OBJECT_NAME,OBJECT_ID FROM DBA_OBJECTS
 WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='`+u.Name+`' AND OBJECT_TYPE='TRIGGER';
COMMIT;`)
		f.pauseAt(t, "after_prog_publish_"+u.StableID, nil, -1)
		f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS S JOIN DBARK_BUSINESS.PROGRAM_IDS P
 ON S.PHYSICAL_ID=P.INITIAL_ID WHERE S.STEP_ID='`+u.StableID+`' AND S.STEP_STATE='EXPECTED' AND P.NAME='`+u.Name+`')`)
		f.assertNotReady(t)
	}
	f.operator(t, 0, args...)
	var automatic verify.Report
	if artifact.Decode([]byte(readFile(t, f.data.file("run/verify.json"))), &automatic) != nil {
		t.Fatal("missing automatic verification")
	}
	f.checkTriggerVerification(t, baseline, automatic)
	f.dm.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS S JOIN DBA_OBJECTS O ON O.OWNER='DBARK_PROBE' AND O.OBJECT_ID=S.PHYSICAL_ID
 JOIN DBARK_BUSINESS.PROGRAM_IDS P ON P.INITIAL_ID=O.OBJECT_ID AND P.NAME=O.OBJECT_NAME
 WHERE S.STEP_STATE='EXPECTED' AND O.OBJECT_TYPE='TRIGGER' AND O.STATUS='VALID')=5 AND
 (SELECT COUNT(*) FROM DBARK_PROBE."Lines")=2 AND (SELECT "n" FROM DBARK_PROBE."Totals" WHERE "id"=1)=42 AND NOT EXISTS(SELECT 1 FROM DBARK_PROBE."Events")`)
	if err := os.Rename(f.data.file("prog"), f.data.file("removed")); err != nil {
		t.Fatal(err)
	}
	f.checkTriggerVerification(t, baseline, f.data.verify(t, 0))
	if err := os.Rename(f.data.file("removed"), f.data.file("prog")); err != nil {
		t.Fatal(err)
	}
	f.operator(t, 0, args...)
	f.rejectOpenTriggerWrites(t, args)
	f.dm.Admin(t, `ALTER TRIGGER DBARK_PROBE."tr_lines" DISABLE;`)
	f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='tr_lines' AND STATUS='VALID')`)
	f.data.verify(t, 7)
	f.assertNotReady(t)
	f.dm.Admin(t, `ALTER TRIGGER DBARK_PROBE."tr_lines" ENABLE;`)
	f.operator(t, 0, args...)
	t.Log("independent structural verification rejected a disabled VALID trigger")
	f.pauseAt(t, "after_prog_install", func() { f.dm.Admin(t, `UPDATE DBARK_PROBE."Totals" SET "n"=99 WHERE "id"=1; COMMIT;`) }, 7)
	f.assertNotReady(t)
}

// Compare the content and structure evidence for every migrated table,
// including the complete union of all five trigger observation scopes.
func (f *programFixture) checkTriggerVerification(t *testing.T, before, after verify.Report) {
	t.Helper()
	want, err := artifact.Hash(f.plan.Checklist(true))
	got, other := artifact.Hash(after.Programmability)
	if err != nil || other != nil || want != got || !after.ReadyForCutover || after.ScopeReport == nil || !after.ScopeComplete || after.Level != "full" ||
		!after.Coverage.ExactTargetScope || after.Coverage.Matched != 9 || len(before.Tables) != 9 || len(after.Tables) != len(before.Tables) {
		t.Fatal("missing full verification of the approved program scope")
	}
	checked := map[string]bool{}
	for i, a := range before.Tables {
		b := after.Tables[i]
		if a.ID != b.ID || checked[b.ID] || !b.CaptureMatched || !b.TargetShape.Matches ||
			len(b.TargetShape.Fingerprint) != 64 || b.TargetShape.Fingerprint != a.TargetShape.Fingerprint ||
			b.TargetShape.PhysicalID != a.TargetShape.PhysicalID || a.Target == nil || b.Target == nil || b.Source == nil ||
			b.Target.ExactCount != b.Target.Scanned || len(b.Target.Digest) != 64 || *a.Target != *b.Target || *b.Source != *b.Target {
			t.Fatal("incomplete or changed per-table verification", i)
		}
		checked[b.ID] = true
	}
	for _, u := range f.plan.Units {
		if u.Trigger != nil && (len(u.Trigger.Tables) == 0 || slices.ContainsFunc(u.Trigger.Tables, func(id string) bool { return !checked[id] })) {
			t.Fatal("unverified trigger scope")
		}
	}
}

func (f *programFixture) rejectOpenTriggerWrites(t *testing.T, args []string) {
	t.Helper()
	preview := func() string {
		t.Helper()
		var r struct {
			Hash string `json:"cleanup_hash"`
		}
		doc := f.data.cli(t, 0, "cleanup", "--dry-run", "--include-verify-details", "--run-dir", "run")
		if json.Unmarshal([]byte(doc), &r) != nil || len(r.Hash) != 64 {
			t.Fatal("no cleanup review")
		}
		return r.Hash
	}
	hash := preview()
	deny := func() {
		t.Helper()
		f.operator(t, 3, args...)
		f.data.cli(t, 7, "cleanup", "--run-dir", "run")
		f.data.cli(t, 7, "cleanup", "--run-dir", "run", "--include-verify-details", "--yes", "--expected-cleanup-hash", hash)
	}
	f.dm.Admin(t, `GRANT UPDATE ON DBARK_PROBE."Lines" TO DBARK_BUSINESS;`)
	deny()
	f.dm.Admin(t, `REVOKE UPDATE ON DBARK_PROBE."Lines" FROM DBARK_BUSINESS;`)
	f.dm.Admin(t, "UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='WRITES_OPEN'; COMMIT;")
	deny()
	f.dm.Admin(t, "UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='READY_FOR_CUTOVER'; COMMIT;")
	if preview() != hash {
		t.Fatal("cleanup changed authenticated details")
	}
	t.Log("business grant and WRITES_OPEN each blocked deployment, preview and confirmed cleanup")
}

func (f *programFixture) triggerReport(t *testing.T, obj string) difftest.Report {
	t.Helper()
	var r difftest.Report
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(f.a.Workspace(t, obj), workspace.ResultFile("test")))), &r); err != nil {
		t.Fatal("test report")
	}
	return r
}
