//go:build dm8

package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const procedureSource = `CREATE TABLE dbo.Ledger (id int NOT NULL PRIMARY KEY, qty int NOT NULL)
GO
CREATE TABLE dbo.Events (code int NULL)
GO
CREATE PROCEDURE dbo.p_adjust @delta int, @affected int OUTPUT, @copy int OUTPUT AS
BEGIN
 SET NOCOUNT ON;
 UPDATE dbo.Ledger SET qty=qty+@delta WHERE id<=2;
 SET @affected=@@ROWCOUNT;
 SET @copy=@delta;
 SELECT id AS K, qty AS V FROM dbo.Ledger ORDER BY id;
 SELECT code AS C FROM dbo.Events ORDER BY code;
END
GO
CREATE PROCEDURE dbo.p_failure @fail int, @affected int OUTPUT AS
BEGIN
 UPDATE dbo.Ledger SET qty=qty+1 WHERE id=1;
 SET @affected=@@ROWCOUNT;
 IF @fail=1
 BEGIN
   ROLLBACK TRANSACTION;
   THROW 51001, 'NEVER_LOG_38', 1;
 END
END
GO
CREATE PROCEDURE dbo.p_error_kind @pick int, @bad varchar(12) AS
BEGIN
 DECLARE @v int;
 IF @pick=1 SET @v=1/(@pick-1);
 ELSE SET @v=CONVERT(int,@bad);
END
GO
CREATE PROCEDURE dbo.p_not_null @delta int AS
BEGIN
 UPDATE dbo.Ledger SET qty=qty+@delta WHERE id=1;
END
GO
CREATE PROCEDURE dbo.p_constraint AS
BEGIN
 INSERT INTO dbo.Ledger (id,qty) VALUES (1,1);
END
GO
CREATE PROCEDURE dbo.p_commit @affected int OUTPUT AS
BEGIN
 UPDATE dbo.Ledger SET qty=qty+5 WHERE id<=2;
 SET @affected=@@ROWCOUNT;
 COMMIT TRANSACTION;
 BEGIN TRANSACTION;
END
GO
CREATE PROCEDURE dbo.p_count AS
BEGIN
 UPDATE dbo.Ledger SET qty=qty WHERE id<=2;
END
GO
`

const goodAdjust = `CREATE PROCEDURE "p_adjust"(DELTA INT, AFFECTED IN OUT INT, COPY IN OUT INT) AS
BEGIN
 UPDATE "Ledger" SET "qty"="qty"+DELTA WHERE "id"<=2;
 AFFECTED := SQL%ROWCOUNT;
 COPY := DELTA;
 SELECT "id" AS K, "qty" AS V FROM "Ledger" ORDER BY "id";
 SELECT "code" AS C FROM "Events";
END;`

const goodFailure = `CREATE PROCEDURE "p_failure"(FAIL INT, AFFECTED IN OUT INT) AS
BEGIN
 UPDATE "Ledger" SET "qty"="qty"+1 WHERE "id"=1;
 AFFECTED := SQL%ROWCOUNT;
 IF FAIL=1 THEN
   ROLLBACK;
   RAISE_APPLICATION_ERROR(-20001, 'NEVER_LOG_38');
 END IF;
END;`

const goodError = `CREATE PROCEDURE "p_error_kind"(PICK INT, BAD VARCHAR(12)) AS
 V INT;
BEGIN
 IF PICK=1 THEN V := 1/(PICK-1); ELSE V := CAST(BAD AS INT); END IF;
EXCEPTION WHEN OTHERS THEN ROLLBACK; RAISE;
END;`

const goodConstraint = `CREATE PROCEDURE "p_constraint" AS
BEGIN
 INSERT INTO "Ledger"("id","qty") VALUES (1,1);
EXCEPTION WHEN OTHERS THEN ROLLBACK; RAISE;
END;`

const goodCommit = `CREATE PROCEDURE "p_commit"(AFFECTED IN OUT INT) AS
BEGIN
 UPDATE "Ledger" SET "qty"="qty"+5 WHERE "id"<=2;
 AFFECTED := SQL%ROWCOUNT;
 COMMIT;
END;`

const goodCount = `CREATE PROCEDURE "p_count" AS BEGIN UPDATE "Ledger" SET "qty"="qty" WHERE "id"<=2; END;`

func TestProcedureSQLServerDM8(t *testing.T) {
	d := startDiff(t, procedureSource)
	d.private = append(d.private, "NEVER_LOG_38", "DIFFERENT_38", "PRIVATE_IMPACT_38")
	d.run(t, 0, d.initArgs("dbo.p_adjust", "dbo.p_failure", "dbo.p_count", "dbo.p_commit", "dbo.p_error_kind", "dbo.p_constraint", "dbo.p_not_null")...)
	d.run(t, 0, d.config("twin", "init")...)
	for _, p := range []struct{ object, sql string }{{"dbo.p_adjust", goodAdjust}, {"dbo.p_failure", goodFailure}, {"dbo.p_count", goodCount}, {"dbo.p_commit", goodCommit}, {"dbo.p_constraint", goodConstraint}} {
		d.compile(t, p.object, p.sql)
		var report struct {
			Readback struct {
				Exists, Valid bool
				Source        bool `json:"source_matches"`
				Returns       any
			}
		}
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(d.a.Workspace(t, p.object), "results/compile.json"))), &report); err != nil || !report.Readback.Valid || !report.Readback.Exists || !report.Readback.Source || report.Readback.Returns != nil {
			t.Fatal("bad procedure catalog readback")
		}
	}
	t.Run("classified-errors", func(t *testing.T) {
		const name = "dbo.p_error_kind"
		var draft struct{ Target struct{ Header string } }
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(d.a.Workspace(t, name), "context.json"))), &draft); err != nil || draft.Target.Header == "" {
			t.Fatal("missing procedure header")
		}
		header := draft.Target.Header
		d.compile(t, name, strings.Replace(goodError, strings.Split(goodError, "\n")[0], header, 1))
		d.a.Write(t, name, "tests/cases.yaml", procedureSuite(t, d, name, []corpusCase{
			{"divide", "call: {arguments: {pick: 1, bad: x}}\nobserve: {result_sets: [], error: true}\ncovers: [$0]"},
			{"convert", "call: {arguments: {pick: 2, bad: x}}\nobserve: {result_sets: [], error: true}\ncovers: [$1]"},
		}))
		procedureErrors(t, d, name, []string{"divide_by_zero", "conversion_failed"})
	})
	t.Run("constraint", func(t *testing.T) {
		const name = "dbo.p_constraint"
		d.a.Write(t, name, "tests/cases.yaml", procedureSuite(t, d, name, []corpusCase{
			{"unique", "fixture: {" + ledgerRows + "}\ncall: {}\nobserve: {result_sets: [], tables: true, rowcount: true, error: true}"},
		}))
		procedureErrors(t, d, name, []string{"constraint_violation"})
	})
	t.Run("not-null", func(t *testing.T) { procedureNotNull(t, d) })
	t.Run("compiled-only", func(t *testing.T) {
		obj := "dbo.p_count"
		answer := "[dbo].[p_count]\n"
		me, task, out := d.a.Next(t, "drafting", obj)
		if out.Code != 0 || task.Claim == "" {
			t.Fatal("missing claim for the procedure")
		}
		confirmConsent(t, d, obj, 3, "未经差分测试 "+answer, "--compiled-only")
		if me.Gate(t, "release", task.ID).Code != 0 {
			t.Fatal("could not release procedure claim")
		}
		confirmConsent(t, d, obj, 2, answer, "--compiled-only")
		confirmConsent(t, d, obj, 0, "未经差分测试 "+answer, "--compiled-only")
		if v := d.a.CLI(t, "status", obj); v.Code != 0 || !strings.Contains(v.Stdout, "compiled_only_consents") || !strings.Contains(v.Stdout, "未经差分测试") || !strings.Contains(v.Stdout, `"state":"compiled"`) {
			t.Fatal("untested approval was not separately listed")
		}
		path := filepath.Join(d.a.Workspace(t, obj), "consents.json")
		if !strings.Contains(readFile(t, path), "未经差分测试") {
			t.Fatal("no explicit decision")
		}
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
			t.Fatal("unprotected decision file")
		}
	})
	for _, item := range procCases {
		t.Run(item.object, func(t *testing.T) {
			if item.object == "dbo.p_count" {
				// p_commit rebuilt a shared dependency. Old physical evidence cannot be reused.
				if out := d.a.CLI(t, d.config("test", item.object)...); out.Code != 3 || !strings.Contains(out.Stderr, "dependencies_changed") {
					t.Fatal("old dependency evidence counted after rebuild")
				}
				d.compile(t, item.object, goodCount)
			}
			text := procedureSuite(t, d, item.object, item.cases)
			d.a.Write(t, item.object, "tests/cases.yaml", text)
			if item.object == "dbo.p_count" {
				if v := d.a.CLI(t, "status", item.object); v.Code != 0 || strings.Contains(v.Stdout, "compiled_only_consents") {
					t.Fatal("stale approval still listed")
				}
			}
			good := d.test(t, 0, item.object)
			if again := d.test(t, 0, item.object); again.Result != good.Result {
				t.Fatal("unstable procedure evidence")
			}
			verifyProcedure(t, d, item.object)
			for _, side := range []string{"source", "target"} {
				if got := d.diagnose(t, 0, d.only(side), side, item.object); got.State != "tested" || got.Status != "diagnosed" {
					t.Fatal("diagnosis changed evidence")
				}
			}
		})
	}
	t.Run("result-order", func(t *testing.T) {
		const obj = "dbo.p_adjust"
		// Both calls return the same bag in opposite orders. Change only
		// the second result set's observation, then restore the suite.
		desc := strings.Replace(goodAdjust, `FROM "Events";`, `FROM "Events" ORDER BY "code" DESC;`, 1)
		d.compile(t, obj, desc)
		d.test(t, 0, obj)
		tests := procedureSuite(t, d, obj, procCases[0].cases)
		d.a.Write(t, obj, "tests/cases.yaml", strings.ReplaceAll(tests, "multiset", "ordered"))
		r := d.test(t, 6, obj)
		if r.reason("several") != "differ result_sets_differ" || r.reason("empty") != "equal" {
			t.Fatal("the selected result-set order was not enforced")
		}
		d.a.Write(t, obj, "tests/cases.yaml", tests)
	})
	for _, m := range procMutants {
		t.Run(m.name, func(t *testing.T) {
			if strings.Count(m.sql, m.old) != 1 {
				t.Fatal("bad mutation")
			}
			d.compile(t, m.object, strings.Replace(m.sql, m.old, m.change, 1))
			r := d.test(t, 6, m.object)
			if why := r.reason(m.test); why != "differ "+m.reason || r.Reason != "test_failed" || r.State != "compiled" {
				t.Fatalf("unexpected rejection: %s %s %s", why, r.State, r.Reason)
			}
			if m.name == "partial-commit" {
				verifyProcedure(t, d, m.object)
			}
			if m.name == "wrong-rowcount" {
				confirmConsent(t, d, m.object, 3, "未经差分测试 [dbo].[p_count]\n", "--compiled-only")
			}
		})
	}
	t.Run("review", func(t *testing.T) { testProcedureReview(t, d) })
	t.Run("twin-guard", func(t *testing.T) {
		obj := "dbo.p_count"
		d.compile(t, obj, goodCount)
		d.db.SQL(t, "USE twin35\nGO\nINSERT INTO dbo.Ledger VALUES(100,1)")
		if out := d.a.CLI(t, d.config("test", obj)...); out.Code != 3 || !strings.Contains(out.Stderr, "dedicated empty twin tables") {
			t.Fatal("non-empty twin was not refused")
		}
		d.db.SQL(t, "USE twin35\nGO\nIF (SELECT COUNT(*) FROM dbo.Ledger WHERE id=100)<>1 THROW 51000, 'unexpected reset', 1; DELETE FROM dbo.Ledger WHERE id=100")
		d.db.SQL(t, "USE twin35\nGO\nCREATE TRIGGER dbo.extra ON dbo.Ledger AFTER UPDATE AS BEGIN SET NOCOUNT ON; END")
		if out := d.a.CLI(t, d.config("test", obj)...); out.Code != 3 || !strings.Contains(out.Stderr, "dedicated empty twin tables") {
			t.Fatal("trigger was not refused")
		}
	})
	d.db.SQL(t, "USE twin35\nGO\nIF EXISTS(SELECT 1 FROM dbo.Ledger) OR EXISTS(SELECT 1 FROM dbo.Events) THROW 51000, 'dirty twin', 1;")
	d.dm.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBARK_SANDBOX."Ledger") AND NOT EXISTS(SELECT 1 FROM DBARK_SANDBOX."Events")`)
}

func procedureSuite(t *testing.T, d *diffRun, object string, cases []corpusCase) string {
	t.Helper()
	return strings.Replace(suiteText(object, d.branches(t, object), cases), "format_version: 1", "format_version: 2", 1)
}

const ledgerRows = "dbo.Ledger: [{id: 2, qty: 30}, {id: 1, qty: 40}, {id: 3, qty: 10}]"

var procCases = []struct {
	object string
	cases  []corpusCase
}{
	{"dbo.p_adjust", []corpusCase{
		{"several", "fixture: {" + ledgerRows + ", dbo.Events: [{code: 2}, {code: null}, {code: 2}, {code: 1}]}\ncall: {arguments: {delta: 3, affected: null, copy: null}}\nobserve: {out_params: [affected, copy], tables: [dbo.Events, dbo.Ledger], result_sets: [ordered, multiset], rowcount: {out_param: affected}, error: true}"},
		{"empty", "call: {arguments: {delta: 1, affected: 42, copy: 4}}\nobserve: {out_params: true, tables: true, result_sets: [ordered, multiset], rowcount: {out_param: affected}, error: true}"},
	}},
	{"dbo.p_failure", []corpusCase{
		{"abort", "fixture: {" + ledgerRows + "}\ncall: {arguments: {fail: 1, affected: null}}\nobserve: {out_params: true, tables: true, result_sets: [], rowcount: {out_param: affected}, error: {message: NEVER_LOG_38}}\ncovers: [$0]"},
		{"normal", "fixture: {" + ledgerRows + "}\ncall: {arguments: {fail: 0, affected: null}}\nobserve: {out_params: true, tables: true, result_sets: [], rowcount: {out_param: affected}, error: true}\ncovers: [$1]"},
	}},
	{"dbo.p_commit", []corpusCase{
		{"durable", "fixture: {" + ledgerRows + "}\ncall: {arguments: {affected: null}}\nobserve: {out_params: true, tables: true, result_sets: [], rowcount: {out_param: affected}, error: true}"},
		{"empty", "call: {arguments: {affected: null}}\nobserve: {out_params: true, tables: true, result_sets: [], rowcount: {out_param: affected}, error: true}"},
	}},
	{"dbo.p_count", []corpusCase{
		{"two", "fixture: {" + ledgerRows + "}\ncall: {}\nobserve: {tables: true, result_sets: [], rowcount: true, error: true}"},
		{"none", "call: {}\nobserve: {tables: true, result_sets: [], rowcount: true, error: true}"},
	}},
}

var procMutants = []struct {
	name, object, sql, old, change, test, reason string
}{
	{"first-result-only", "dbo.p_adjust", goodAdjust, `SELECT "code" AS C FROM "Events";`, "", "several", "result_set_count_differs"},
	{"reverse-ordered", "dbo.p_adjust", goodAdjust, `ORDER BY "id"`, `ORDER BY "id" DESC`, "several", "result_sets_differ"},
	{"drop-duplicate", "dbo.p_adjust", goodAdjust, `SELECT "code"`, `SELECT DISTINCT "code"`, "several", "result_sets_differ"},
	{"wrong-output", "dbo.p_adjust", goodAdjust, "COPY := DELTA;", "COPY := DELTA+1;", "several", "out_params_differ"},
	{"later-rowcount", "dbo.p_adjust", goodAdjust, "AFFECTED := SQL%ROWCOUNT;", `UPDATE "Ledger" SET "qty"="qty" WHERE "id"=1; AFFECTED := SQL%ROWCOUNT;`, "several", "rowcount_differs"},
	{"wrong-rowcount", "dbo.p_count", goodCount, "<=2", "=1", "two", "rowcount_differs"},
	{"wrong-final-state", "dbo.p_count", goodCount, `SET "qty"="qty"`, `SET "qty"="qty"+1`, "two", "table_state_differs"},
	{"swallow", "dbo.p_failure", goodFailure, "RAISE_APPLICATION_ERROR(-20001, 'NEVER_LOG_38');", "RETURN;", "abort", "target_raised_no_error"},
	{"changed-category", "dbo.p_failure", goodFailure, "RAISE_APPLICATION_ERROR(-20001, 'NEVER_LOG_38');", "AFFECTED := 1 / (FAIL - 1);", "abort", "error_differs"},
	{"changed-message", "dbo.p_failure", goodFailure, "'NEVER_LOG_38'", "'DIFFERENT_38'", "abort", "error_message_differs"},
	{"partial-commit", "dbo.p_failure", goodFailure, "ROLLBACK;", "COMMIT;", "abort", "partial_writes_differ"},
}

func verifyProcedure(t *testing.T, d *diffRun, object string) {
	t.Helper()
	text := readFile(t, filepath.Join(d.a.Workspace(t, object), "results/test.json"))
	if strings.Contains(text, "NEVER_LOG_38") || strings.Contains(text, "DIFFERENT_38") || strings.Contains(text, "-20001") || strings.Contains(text, `"code": "51001"`) {
		t.Fatal("procedure report leaked an error")
	}
	type digest struct {
		Hash string `json:"digest"`
	}
	type observation struct {
		Kind, Category string
		Procedure      struct {
			Transaction string
			Isolation   string   `json:"fixture_isolation"`
			Partial     bool     `json:"partial_writes"`
			Durable     bool     `json:"durable_writes"`
			Rollback    bool     `json:"rolled_back"`
			Initial     []digest `json:"initial_tables"`
			Tables      []digest
			Final       []digest `json:"after_caller_rollback"`
			Results     []struct {
				Count int `json:"rows"`
			} `json:"result_sets"`
			Out      []string `json:"out_params"`
			RowCount *int64   `json:"rowcount"`
		}
	}
	var r struct {
		Cases []struct {
			Name, Verdict  string
			Source, Target []observation
		}
	}
	if json.Unmarshal([]byte(text), &r) != nil || len(r.Cases) != 2 {
		t.Fatal("missing procedure report")
	}
	for _, k := range r.Cases {
		if len(k.Source) != 2 || len(k.Target) != 2 {
			t.Fatal("missing repeats")
		}
		for i := range k.Source {
			a, b := k.Source[i].Procedure, k.Target[i].Procedure
			if len(a.Tables) == 0 || len(a.Tables) != len(b.Tables) || len(a.Initial) != len(a.Tables) ||
				len(a.Final) != len(a.Tables) || len(b.Final) != len(b.Tables) || !slices.Equal(a.Initial, b.Initial) || a.Tables[0].Hash == "" {
				t.Fatal("missing table proof")
			}
			if k.Verdict == "equal" && (!slices.Equal(a.Tables, b.Tables) || !slices.Equal(a.Final, b.Final)) {
				t.Fatal("different table states passed")
			}
			if k.Name == "abort" {
				if a.RowCount != nil || b.RowCount != nil || len(a.Out)+len(b.Out) != 0 {
					t.Fatal("a failed call invented output values or a row count")
				}
			} else {
				want, known := map[string]int64{"several": 2, "empty": 0, "normal": 1, "durable": 2, "two": 2, "none": 0}[k.Name]
				if !known || a.RowCount == nil || b.RowCount == nil || *a.RowCount != want || *b.RowCount != want {
					t.Fatal("the recorded count must match the DML, including zero-row updates")
				}
			}
			switch k.Name {
			case "several":
				if len(b.Results) != 2 || b.Results[1].Count != 4 || len(b.Out) != 2 || a.Transaction != "open" || b.Transaction != "open" {
					t.Fatal("missing procedure output evidence")
				}
			case "abort":
				if !a.Rollback || a.Partial || k.Source[i].Category != "user_raised" {
					t.Fatal("missing rollback")
				}
				if k.Verdict == "equal" && (!b.Rollback || b.Partial) || k.Verdict == "differ" && (b.Transaction != "committed" || !b.Partial || !b.Durable || b.Isolation != "rebuild") {
					t.Fatal("incorrect partial write evidence")
				}
			}
			if object == "dbo.p_commit" && (a.Transaction != "committed" || b.Transaction != "committed" || b.Isolation != "rebuild" || b.Durable != (k.Name == "durable")) {
				t.Fatal("missing per-case DDL rebuild")
			}
		}
	}
}

func confirmConsent(t *testing.T, d *diffRun, obj string, code int, answer string, flags ...string) {
	t.Helper()
	args := append([]string{"consent", obj, "--approver", "operator", "--reason", "single item reviewed"}, flags...)
	if out := d.a.CLI(t, args...); out.Code != 2 {
		t.Fatal("scripted consent accepted")
	}
	out := d.bin.RunTTY(t, d.dir, nil, "to confirm: ", answer, append([]string{"prog"}, args...)...)
	d.check(t, out)
	if out.Code != code {
		t.Fatalf("unexpected confirmation status %d, expected %d", out.Code, code)
	}
}

func testProcedureReview(t *testing.T, d *diffRun) {
	plan, sql := scopedProcedureReview(t, d, nil)
	const obj = "dbo.p_adjust"
	dir := d.a.Workspace(t, obj)
	d.a.Write(t, obj, "disposition.json", strings.Replace(plan, "verify both sets", "check all columns", 1))
	d.compile(t, obj, sql)
	if r := d.test(t, 6, obj); r.reason("several") != "differ out_params_differ" || !strings.Contains(readFile(t, filepath.Join(dir, "results/test.json")), "pending_testing_strategies") {
		t.Fatal("changed proposal kept previous consents")
	}
}

func scopedProcedureReview(t *testing.T, d *diffRun, pending func()) (string, string) {
	t.Helper()
	const obj = "dbo.p_adjust"
	const answer = "[dbo].[p_adjust]\n"
	sql := strings.Replace(goodAdjust, "COPY := DELTA;", "IF DELTA=3 THEN COPY:=DELTA+1; ELSE COPY:=DELTA; END IF;", 1)
	d.compile(t, obj, sql)
	if d.test(t, 6, obj).reason("several") != "differ out_params_differ" {
		t.Fatal("scope was not measured")
	}
	dir := d.a.Workspace(t, obj)
	result := func() string { return readFile(t, filepath.Join(dir, "results/test.json")) }
	var report struct {
		Cases []struct {
			Name       string
			Difference *struct {
				Hash        string `json:"difference_hash"`
				Observation string
			}
		}
	}
	if err := json.Unmarshal([]byte(result()), &report); err != nil || len(report.Cases) != 2 || report.Cases[0].Difference == nil || report.Cases[1].Difference != nil {
		t.Fatal("missing precise difference")
	}
	diff := report.Cases[0].Difference
	if diff.Observation != "out_params.2" || len(diff.Hash) != 64 {
		t.Fatal("invalid scope")
	}
	plan := fmt.Sprintf(`{"format_version":2,"strategy":"translate","reason":"reviewed","differences":[{"id":"novel","description":"new output","reason":"reviewed separately","impact":"PRIVATE_IMPACT_38","case":"several","observation":"out_params.2","difference_hash":"%s"}],"testing_strategy":[{"risk":"multiple_result_sets","plan":"verify both sets","cases":["several","empty"]}]}`, diff.Hash)
	d.a.Write(t, obj, "disposition.json", strings.Replace(plan, "novel", "unknown", 1))
	if v := d.a.CLI(t, "lint", obj); v.Code != 6 || !strings.Contains(v.Stdout, "invalid_disposition") {
		t.Fatal("unknown difference accepted")
	}
	d.a.Write(t, obj, "disposition.json", plan)
	d.compile(t, obj, sql)
	if d.test(t, 6, obj).reason("several") != "differ out_params_differ" {
		t.Fatal("agent proposal counted as approval")
	}
	confirmConsent(t, d, obj, 2, "wrong\n", "--difference", "several")
	confirmConsent(t, d, obj, 0, answer, "--difference", "several")
	check := func(ready bool) {
		t.Helper()
		var r struct {
			diffResult
			Pending []string `json:"pending_testing_strategies"`
			Gate    *struct {
				Catalog     int      `json:"catalog_version"`
				Mode        string   `json:"verification_mode"`
				Differences []string `json:"approved_difference_ids"`
				Hashes      []string `json:"item_approval_hashes"`
			} `json:"release_conditions"`
		}
		out := d.a.CLI(t, d.config("test", obj)...)
		if out.Code != 0 || json.Unmarshal([]byte(out.Stdout), &r) != nil || r.State != "tested" ||
			r.reason("several") != "equal_under_approved_diff" || r.reason("empty") != "equal" {
			t.Fatal("manual strategy or exact difference lost")
		}
		if !ready {
			if r.Gate != nil || !slices.Equal(r.Pending, []string{"multiple_result_sets"}) || !strings.Contains(result(), "pending_testing_strategies") {
				t.Fatal("manual risk was not gated")
			}
			return
		}
		g := r.Gate
		if len(r.Pending) != 0 || g == nil || g.Catalog != 2 || g.Mode != "tested" || !slices.Equal(g.Differences, []string{"novel"}) ||
			len(g.Hashes) != 2 || g.Hashes[0] == g.Hashes[1] || len(g.Hashes[0]) != 64 || len(g.Hashes[1]) != 64 || strings.Contains(result(), "pending_testing_strategies") {
			t.Fatal("missing separate strategy and difference approvals")
		}
	}
	check(false)
	if pending != nil {
		pending()
	}
	confirmConsent(t, d, obj, 0, answer, "--testing-strategy", "multiple_result_sets")
	check(true)
	return plan, sql
}

func procedureErrors(t *testing.T, d *diffRun, obj string, want []string) {
	t.Helper()
	out := d.a.CLI(t, d.config("test", obj)...)
	if out.Code != 0 && out.Code != 6 {
		t.Fatalf("procedure execution refused with %d", out.Code)
	}
	var r struct {
		Cases []struct {
			Reason         string
			Source, Target []struct {
				Kind, Category string
				Procedure      struct{ Transaction string }
			}
		}
	}
	path := filepath.Join(d.a.Workspace(t, obj), "results/test.json")
	if err := json.Unmarshal([]byte(readFile(t, path)), &r); err != nil || len(r.Cases) != len(want) {
		t.Fatal("incomplete error proof")
	}
	for i, c := range r.Cases {
		if len(c.Source) != 2 || len(c.Target) != 2 {
			t.Fatal("not repeated")
		}
		a, b := c.Source[0], c.Target[0]
		if c.Reason != "" || a.Category != want[i] || b.Category != want[i] || a.Kind != "error" || b.Kind != "error" {
			t.Errorf("error %d: %s %s/%s %s/%s", i, c.Reason, a.Category, b.Category, a.Procedure.Transaction, b.Procedure.Transaction)
		}
	}
	if out.Code != 0 {
		t.Error("classified errors did not pass")
	}
}
