//go:build dm8

package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/testkit"
)

type diffResult struct {
	Status, State, Reason string
	Basis                 string `json:"coverage_basis"`
	Coverage              string
	Uncovered             []string `json:"uncovered_branches"`
	Reasons               []string
	Cases                 []struct{ Name, Verdict, Reason string }
	Findings              []struct {
		Code, File string
		Line       int
	}
	Suite  string `json:"test_suite_hash"`
	Result string `json:"test_result_hash"`
}

func (r diffResult) reason(name string) string {
	for _, k := range r.Cases {
		if k.Name == name {
			return strings.TrimSpace(k.Verdict + " " + k.Reason)
		}
	}
	return "missing"
}

// diffRun adds a registered sandbox and a twin that was restored from a
// backup of the source on the same server.
type diffRun struct {
	*progRun
	dm  testkit.DM8
	src string
	a   testkit.Agent
}

const twinAccount = "  twin: {dsn_env: TWIN35, ca_file: 'CA_FILE'}\n"

func startDiff(t *testing.T, source string) *diffRun {
	t.Helper()
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("requires SQL Server and DM8")
	}
	t.Parallel()
	dm := testkit.StartDM8(t)
	dm.PreparePrograms(t)
	dsn, ca := dm.Gateway(t)
	box, witness := dm.ProgramURLs(dsn)
	d := &diffRun{dm: dm, progRun: startProgWith(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca, source, twinAccount)}
	d.src = strings.TrimPrefix(d.env[0], "SRC35=")
	d.restore(t, "twin35")
	twin := strings.Replace(d.src, "database=prog35", "database=twin35", 1)
	d.env = append(d.env, "BOX35="+box, "WIT35="+witness, "TWIN35="+twin)
	d.private = []string{"10.5", "中文", "(empty)", "database="}
	d.agent.Check = d.check
	d.a = d.agent
	d.a.Env = []string{"BOX35=" + box, "TWIN35=" + twin} // production stays out of reach
	d.run(t, 0, "inspect", "--config", "migration.yaml")
	d.run(t, 0, "triage")
	d.run(t, 0, d.initArgs()...)
	d.run(t, 0, "sandbox", "init", "--config", "migration.yaml")
	return d
}

func (d *diffRun) restore(t *testing.T, name string) {
	t.Helper()
	d.db.SQL(t, `BACKUP DATABASE prog35 TO DISK='/tmp/prog35.bak' WITH INIT
GO
RESTORE DATABASE `+name+` FROM DISK='/tmp/prog35.bak' WITH MOVE 'prog35' TO '/tmp/`+name+`.mdf', MOVE 'prog35_log' TO '/tmp/`+name+`.ldf', REPLACE`)
}

func (d *diffRun) config(args ...string) []string { return append(args, "--config", "migration.yaml") }

// test runs the gate and checks that exit code and state agree.
func (d *diffRun) test(t *testing.T, code int, object string) diffResult {
	t.Helper()
	out := d.a.CLI(t, d.config("test", object)...)
	var r diffResult
	if out.Stdout != "" && json.Unmarshal([]byte(out.Stdout), &r) != nil {
		t.Fatalf("invalid JSON %+v", out)
	}
	if out.Code != code || (code == 0) != (r.State == "tested") {
		t.Fatalf("test %s: want %d, got %+v", object, code, out)
	}
	return r
}

func (d *diffRun) compile(t *testing.T, object, sql string) {
	t.Helper()
	d.a.Write(t, object, "target.sql", sql)
	if out := d.a.CLI(t, d.config("compile", object)...); out.Code != 0 {
		report, _ := os.ReadFile(filepath.Join(d.a.Workspace(t, object), "results/compile.json"))
		t.Fatalf("compile %s: %+v\n%s", object, out, report)
	}
}

func (d *diffRun) branches(t *testing.T, object string) []string {
	t.Helper()
	var o struct{ Branches []struct{ ID string } }
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(d.a.Workspace(t, object), "outline.json"))), &o); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, b := range o.Branches {
		ids = append(ids, b.ID)
	}
	return ids
}

// suite renders cases. Each observes both the value and an error.
func suiteText(object string, ids []string, cases []corpusCase, without ...string) string {
	out := "format_version: 1\nobject: " + object + "\ncases:\n"
	for _, c := range cases {
		if slices.Contains(without, c.name) {
			continue
		}
		text := c.text
		for i := len(ids) - 1; i >= 0; i-- {
			text = strings.ReplaceAll(text, fmt.Sprintf("$%d", i), ids[i])
		}
		if !strings.Contains(text, "observe:") {
			text += "\nobserve: {return: true, error: true}"
		}
		out += "- name: " + c.name + "\n  " + strings.ReplaceAll(text, "\n", "\n  ") + "\n"
	}
	return out
}

// Every wrong translation compiles, and none of them reaches tested.
func TestDifftestCorpusSQLServerDM8(t *testing.T) {
	source := corpusTables
	for _, o := range corpus {
		source += o.source + "\nGO\n"
	}
	d := startDiff(t, source)
	d.db.SQL(t, "USE twin35\nGO\n"+corpusTrigger)
	d.run(t, 0, d.config("twin", "init")...)
	classes := map[string]int{}
	for _, o := range corpus {
		ids := d.branches(t, o.name)
		d.compile(t, o.name, o.good)
		d.a.Write(t, o.name, "tests/cases.yaml", suiteText(o.name, ids, o.cases))
		good := d.test(t, 0, o.name)
		if good.Basis != "declared" || good.Coverage != "complete" || len(good.Cases) != len(o.cases) {
			t.Fatalf("%s: %+v", o.name, good)
		}
		if again := d.test(t, 0, o.name); again.Result != good.Result || again.Suite != good.Suite {
			t.Fatalf("%s: repeating the suite changed its result", o.name)
		}
		for _, m := range o.mutants {
			if strings.Count(o.good, m.old) != 1 {
				t.Fatalf("%s: %s does not apply", o.name, m.name)
			}
			d.compile(t, o.name, strings.Replace(o.good, m.old, m.new, 1))
			d.a.Write(t, o.name, "tests/cases.yaml", suiteText(o.name, ids, o.cases, m.without...))
			r := d.test(t, 6, o.name)
			if r.State != "compiled" || r.Reason != "test_failed" {
				t.Errorf("%s, %s: %s %s", o.name, m.name, r.State, r.Reason)
			}
			var seen []string
			for _, k := range r.Cases {
				seen = append(seen, k.Verdict+" "+k.Reason)
			}
			if m.want != "" && !slices.Contains(seen, "differ "+m.want) {
				t.Errorf("%s, %s: want %s, got %v", o.name, m.name, m.want, seen)
			}
			// Without the telling cases nothing differs. Only the coverage
			// report stands between this text and tested.
			if m.want == "" && (slices.ContainsFunc(seen, func(s string) bool { return s != "equal " }) ||
				!slices.Contains(r.Reasons, "branches_uncovered") && !slices.Contains(r.Reasons, "default_not_exercised")) {
				t.Errorf("%s, %s: %v %v", o.name, m.name, seen, r.Reasons)
			}
			classes[m.class]++
		}
		d.compile(t, o.name, o.good) // callers need the right one
	}
	for _, class := range []string{nullInverted, offByOne, branchDeleted, integerDivision, emptyOrNull} {
		if classes[class] == 0 {
			t.Error("no mutant of class", class)
		}
	}
	t.Logf("mutants per class: %v", classes)
	d.claims(t)
	d.together(t)
	d.sides(t)
	d.sensitive(t)
	d.db.SQL(t, `USE twin35
IF (SELECT COUNT(*) FROM dbo.Lines)<>2 OR (SELECT COUNT(*) FROM dbo.Audit)<>0 OR (SELECT COUNT(*) FROM sys.triggers WHERE is_disabled=1)<>0
  OR (SELECT COUNT(*) FROM sys.foreign_keys WHERE is_disabled=1 OR is_not_trusted=1)<>0 THROW 50001,'the twin changed',1`)
	// One case wrote the largest identity value. The next one starts over.
	d.dm.AssertSQL(t, `(SELECT COUNT(*) FROM "DBARK_SANDBOX"."Lines")=0 AND IDENT_CURRENT('DBARK_SANDBOX.Lines')=1`)
}

// claims checks who may test what while two agents hold a routine and its
// caller. Every object of the corpus is compiled by now.
func (d *diffRun) claims(t *testing.T) {
	t.Helper()
	callee, _, out := d.a.Next(t, "callee", "dbo.fn_net")
	if out.Code != 0 {
		t.Fatalf("%+v", out)
	}
	caller, _, out := d.a.Next(t, "caller", "dbo.fn_open")
	if out.Code != 0 {
		t.Fatalf("%+v", out)
	}
	i := slices.IndexFunc(corpus, func(o corpusObject) bool { return o.name == "dbo.fn_open" })
	caller.Write(t, "dbo.fn_open", "tests/cases.yaml", suiteText("dbo.fn_open", d.branches(t, "dbo.fn_open"), corpus[i].cases))
	args := d.config("test", "dbo.fn_open")
	for name, a := range map[string]testkit.Agent{"no claim": d.a, "claim of the callee": callee} {
		if out := a.Gate(t, args...); out.Code != 3 || !strings.Contains(out.Stdout, "claimed_by_other") {
			t.Fatalf("%s: %+v", name, out)
		}
	}
	// The callee stays with its agent. The test only looks at it.
	if out := caller.Gate(t, args...); out.Code != 0 {
		t.Fatalf("%+v", out)
	}
	for object, a := range map[string]testkit.Agent{"dbo.fn_net": callee, "dbo.fn_open": caller} {
		if out := a.Gate(t, "release", object); out.Code != 0 {
			t.Fatalf("%+v", out)
		}
	}
}

// together lets two agents take the corpus through every gate at the same
// time, in one sandbox and one twin.
func (d *diffRun) together(t *testing.T) {
	t.Helper()
	drafts := map[string]corpusObject{}
	branches := map[string][]string{}
	for _, o := range corpus {
		id := filepath.Base(d.a.Workspace(t, o.name))
		drafts[id], branches[id] = o, d.branches(t, o.name)
		d.a.Write(t, o.name, "target.sql", "-- to do\n")
	}
	var mu sync.Mutex
	var finished []string
	waited := false
	var start, wg sync.WaitGroup
	start.Add(2)
	for _, name := range []string{"agent-1", "agent-2"} {
		wg.Go(func() {
			ready := sync.OnceFunc(start.Done)
			defer ready()
			for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); {
				me, task, out := d.a.Next(t, name)
				if out.Code == 4 { // the other agent holds what is left
					time.Sleep(100 * time.Millisecond)
					continue
				}
				if out.Code != 0 {
					t.Errorf("next: %+v", out)
					return
				}
				if task.Status == "queue_done" {
					return
				}
				o := drafts[task.ID]
				me.Write(t, task.ID, "target.sql", o.good)
				me.Write(t, task.ID, "tests/cases.yaml", suiteText(o.name, branches[task.ID], o.cases))
				for _, args := range [][]string{{"lint", task.ID}, d.config("compile", task.ID), d.config("test", task.ID), {"release", task.ID}} {
					if args[0] == "test" {
						ready()
						start.Wait() // the first two begin together
					}
					out := me.Gate(t, args...)
					mu.Lock()
					waited = waited || args[0] == "test" && strings.Contains(out.Stderr, "waiting for another dbark command")
					mu.Unlock()
					if out.Code != 0 {
						t.Errorf("%v: %+v", args, out)
						return
					}
				}
				mu.Lock()
				finished = append(finished, o.name)
				mu.Unlock()
			}
			t.Error("no end")
		})
	}
	wg.Wait()
	// A caller may finish before the routine it needs is tested. Before that
	// one is compiled, its own compile would have failed above.
	if len(finished) != len(corpus) || !waited {
		t.Fatalf("finished %v, waited %v", finished, waited)
	}
}

type wireType struct {
	name, typ string
	values    []string
}

// wireTypes lists every source type that the route can carry, with values at
// the edges of both servers.
var wireTypes = []wireType{
	{"bit", "bit", []string{"true", "false"}},
	{"tinyint", "tinyint", []string{"0", "255"}},
	{"smallint", "smallint", []string{"-32768", "32767"}},
	{"int", "int", []string{"-2147483648", "2147483647"}},
	{"bigint", "bigint", []string{"-9223372036854775808", "9223372036854775807"}},
	{"decimal", "decimal(38,10)", []string{"-9999999999999999999999999999.9999999999", "0.0000000001", "0"}},
	{"money", "money", []string{"-922337203685477.5808", "922337203685477.5807"}},
	{"smallmoney", "smallmoney", []string{"-214748.3648", "0.0001"}},
	{"real", "real", []string{"1.1", "-3.4e38"}},
	{"float", "float", []string{"0.1", "-1.7976931348623157e308"}},
	{"char", "char(5)", []string{"'a'", "''", "'abcde'"}},
	{"varchar", "varchar(20)", []string{"''", "' '", "'NEVER_LOG  '"}},
	{"nchar", "nchar(5)", []string{"'中'", "''", "'中文中文中'"}},
	{"nvarchar", "nvarchar(20)", []string{"''", "'中文🧪 é'", "'一二三四五六七八九十一二三四五六七八九十'", `"a\nb'\"\t"`}},
	{"binary", "binary(4)", []string{"'0x00ff'", "'0x01020304'"}},
	{"varbinary", "varbinary(20)", []string{"'0x'", "'0x00ff00'"}},
	{"uuid", "uniqueidentifier", []string{"01234567-89ab-cdef-0123-456789abcdef"}},
	{"date", "date", []string{"0001-01-01", "9999-12-31"}},
	{"time", "time(3)", []string{"'00:00:00'", "'23:59:59.999'"}},
	{"datetime", "datetime", []string{"1753-01-01T00:00:00", "9999-12-31T23:59:59.997"}},
	{"smalldatetime", "smalldatetime", []string{"1900-01-01T00:00:00", "2079-06-06T23:59:00"}},
	{"datetime2", "datetime2(6)", []string{"0001-01-01T00:00:00", "9999-12-31T23:59:59.999999"}},
	{"datetimeoffset", "datetimeoffset(3)", []string{"2024-02-29T23:59:59.999+08:00", "2024-02-29T00:00:00-11:30"}},
}

// longTypes do not fit into one DM8 row with the others.
var longTypes = []wireType{
	{"longtext", "nvarchar(4000)", []string{"'" + strings.Repeat("中", 4000) + "'"}},
	{"longcode", "varchar(8000)", []string{"'" + strings.Repeat("x", 8000) + "'"}},
}

const ageSource = `CREATE FUNCTION dbo.fn_age(@born datetime2(3), @now datetime2(3)) RETURNS int AS
BEGIN
  IF @now IS NULL SET @now = SYSDATETIME() /* NEVER_LOG_35 */
  RETURN DATEDIFF(day, @born, @now)
END
GO
`

const goodAge = `CREATE FUNCTION "fn_age"(BORN TIMESTAMP(3), NOW TIMESTAMP(3)) RETURN INT AS
BEGIN
  IF NOW IS NULL THEN
    RETURN DATEDIFF(DAY, BORN, SYSDATE);
  END IF;
  RETURN DATEDIFF(DAY, BORN, NOW);
END;`

func typesSource() string {
	var params, columns []string
	out := ""
	for _, w := range wireTypes {
		params = append(params, "@p_"+w.name+" "+w.typ)
		columns = append(columns, "c_"+w.name+" "+w.typ+" NULL")
		out += "CREATE FUNCTION dbo.fn_r_" + w.name + "(@v " + w.typ + ") RETURNS " + w.typ + " AS BEGIN RETURN @v END\nGO\n"
	}
	for _, w := range longTypes {
		out += "CREATE FUNCTION dbo.fn_r_" + w.name + "(@v " + w.typ + ") RETURNS " + w.typ + " AS BEGIN RETURN @v END\nGO\n"
	}
	return "CREATE TABLE dbo.Everything (id int NOT NULL PRIMARY KEY, " + strings.Join(columns, ", ") + ")\nGO\n" + out +
		"CREATE FUNCTION dbo.fn_all(" + strings.Join(params, ", ") + ") RETURNS int AS BEGIN DECLARE @n int\nSELECT @n = COUNT(*) FROM dbo.Everything\nRETURN @n END\nGO\n"
}

// header builds the declaration from context.json, as an agent would.
func (d *diffRun) header(t *testing.T, object string) string {
	t.Helper()
	var c struct {
		Target struct {
			Quoted     string
			Parameters []struct {
				Name string
				Type string `json:"target_type"`
			}
			Returns struct {
				Type string `json:"target_type"`
			}
		}
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(d.a.Workspace(t, object), "context.json"))), &c); err != nil {
		t.Fatal(err)
	}
	var params []string
	for _, p := range c.Target.Parameters {
		params = append(params, p.Name+" "+p.Type)
	}
	return "CREATE FUNCTION " + c.Target.Quoted + "(" + strings.Join(params, ", ") + ") RETURN " + c.Target.Returns.Type + " AS\n"
}

// Values of every type survive both servers, and nothing but the registered
// twin, the compiled texts and a person's decision lets a suite pass.
func TestDifftestGatesSQLServerDM8(t *testing.T) {
	d := startDiff(t, ageSource+typesSource()+`CREATE TABLE dbo.Filled (id int NOT NULL PRIMARY KEY)
GO
INSERT dbo.Filled VALUES (1)
GO
`)
	const age = "dbo.fn_age"
	refused := func(code int, a testkit.Agent, want string, args ...string) {
		t.Helper()
		out := a.CLI(t, d.config(args...)...)
		if out.Code != code || !strings.Contains(out.Stderr, want) {
			t.Fatalf("%v: want %d %q, got %+v", args, code, want, out)
		}
	}
	operator := d.agent
	operator.Env = d.env
	at := func(a testkit.Agent, twin string) testkit.Agent {
		a.Env = append(slices.Clone(a.Env), "TWIN35="+twin)
		return a
	}
	twinURL := strings.Replace(d.src, "database=prog35", "database=twin35", 1)

	ids := d.branches(t, age)
	fixed := corpusCase{"fixed", "call: {arguments: {born: 2024-02-28T10:00:00, now: 2024-03-01T09:00:00}}\ncovers: [$1]"}
	today := corpusCase{"today", "call: {arguments: {born: 2024-02-28T10:00:00, now: null}}\ncovers: [$0]"}
	masked := corpusCase{"today", today.text + "\nnondeterministic: {return: 'reads the current date'}"}
	suite := func(cases ...corpusCase) {
		t.Helper()
		d.a.Write(t, age, "tests/cases.yaml", suiteText(age, ids, cases))
	}
	suite(fixed)

	// The twin may not be production, whatever its address looks like.
	d.compile(t, age, goodAge)
	refused(3, d.a, "prog twin init", "test", age)
	refused(7, at(operator, d.src), "is the production source", "twin", "init")
	refused(7, at(operator, strings.Replace(d.src, "database=prog35", "database=PROG35", 1)), "is the production source", "twin", "init")
	refused(3, d.a, "", "twin", "init") // an agent has no production credential
	d.run(t, 0, d.config("twin", "init")...)
	refused(7, at(d.a, d.src), "is the production source", "test", age)
	d.restore(t, "copy35")
	refused(7, at(d.a, strings.Replace(d.src, "database=prog35", "database=copy35", 1)), "not the registered one", "test", age)

	// Both sides read the clock of the same day. Equal values prove nothing.
	suite(fixed, today)
	if r := d.test(t, 6, age); r.reason("fixed") != "equal" || r.reason("today") != "differ undeclared_nondeterminism" {
		t.Fatalf("%+v", r)
	}
	suite(fixed, masked)
	if r := d.test(t, 6, age); r.reason("today") != "not_comparable nondeterminism_not_approved" || r.Reasons[0] != "cases_not_comparable" {
		t.Fatalf("%+v", r)
	}
	// One side alone sees the clock too, and asks for no decision of a person.
	if r := d.diagnose(t, 0, d.only("source"), "source", age); r.outcome("today") != "value" || r.State != "compiled" {
		t.Fatalf("%+v", r)
	}
	suite(fixed, today)
	if r := d.diagnose(t, 6, d.only("source"), "source", age); r.outcome("today") != "undeclared_nondeterminism" {
		t.Fatalf("%+v", r)
	}
	suite(fixed, masked)
	waive := func(code int, answer string, args ...string) {
		t.Helper()
		out := d.bin.RunTTY(t, d.dir, nil, "to confirm: ", answer, append([]string{"prog", "waive", age}, args...)...)
		d.check(t, out)
		if out.Code != code {
			t.Fatalf("waive %v: %+v", args, out)
		}
	}
	excuse := []string{"--nondeterministic", "today", "--reason", "only the current date"}
	if out := d.a.CLI(t, append([]string{"waive", age}, excuse...)...); out.Code != 2 {
		t.Fatalf("a script approved a case: %+v", out)
	}
	waive(2, "fn_age\n", excuse...)
	d.test(t, 6, age)
	waive(0, "[dbo].[fn_age]\n", excuse...)
	d.test(t, 0, age)

	// The fixed path must still reject a clock when it happens to return
	// the expected two days. Only the null argument has a clock waiver.
	badAge := strings.Replace(goodAge, "DATEDIFF(DAY, BORN, NOW)", "CASE WHEN SYSDATE < DATE '2200-01-01' THEN 2 ELSE 3 END", 1)
	d.compile(t, age, badAge)
	waive(0, "[dbo].[fn_age]\n", excuse...)
	if r := d.test(t, 6, age); r.reason("fixed") != "differ undeclared_nondeterminism" || r.reason("today") != "equal" {
		t.Fatalf("%+v", r)
	}
	if r := d.diagnose(t, 6, d.only("target"), "target", age); r.outcome("fixed") != "undeclared_nondeterminism" {
		t.Fatalf("%+v", r)
	}

	// The translation may put the fixed path first and return early.
	d.compile(t, age, d.header(t, age)+`BEGIN
  IF NOW IS NOT NULL THEN RETURN DATEDIFF(DAY, BORN, NOW); END IF;
  RETURN DATEDIFF(DAY, BORN, SYSDATE);
END;`)
	if r := d.diagnose(t, 0, d.only("target"), "target", age); r.outcome("fixed") != "value" {
		t.Fatalf("%+v", r)
	}
	waive(0, "[dbo].[fn_age]\n", excuse...)
	d.test(t, 0, age)

	// The decision holds for one translation only.
	d.compile(t, age, strings.Replace(goodAge, "BORN, SYSDATE", "BORN, SYSDATE + 1", 1))
	if r := d.test(t, 6, age); r.reason("today") != "not_comparable nondeterminism_not_approved" {
		t.Fatalf("%+v", r)
	}
	d.compile(t, age, goodAge)

	// A person may also accept a branch without a case.
	suite(fixed)
	if r := d.test(t, 6, age); !slices.Equal(r.Uncovered, ids[:1]) || !slices.Equal(r.Reasons, []string{"branches_uncovered"}) {
		t.Fatalf("%+v", r)
	}
	waive(0, "[dbo].[fn_age]\n", "--branch", ids[0], "--reason", "reads the clock")
	first := d.test(t, 0, age)
	if first.Coverage != "waived" {
		t.Fatalf("%+v", first)
	}

	// The answer counts for what was shown, and an agent may go on meanwhile.
	holder, _, out := d.a.Next(t, "agent", age)
	if out.Code != 0 {
		t.Fatalf("%+v", out)
	}
	for _, changed := range []bool{true, false} {
		want := 0
		if changed {
			want = 7
		}
		out := d.bin.RunTTYWith(t, d.dir, nil, "to confirm: ", func() string {
			if changed {
				holder.Write(t, age, "target.sql", goodAge+"\n-- changed")
			}
			if out := holder.Gate(t, "lint", age); out.Code != 0 {
				t.Errorf("the question holds a lock: %+v", out)
			}
			return "[dbo].[fn_age]"
		}, "prog", "waive", age, "--branch", ids[0], "--reason", "reads the clock")
		d.check(t, out)
		if out.Code != want {
			t.Fatalf("changed %v: %+v", changed, out)
		}
		holder.Write(t, age, "target.sql", goodAge)
	}
	if out := holder.Gate(t, "release", age); out.Code != 0 {
		t.Fatalf("%+v", out)
	}
	d.compile(t, age, goodAge)
	first = d.test(t, 0, age)

	// A changed suite loses tested at once and gets it back only by a run.
	state := func(want string) {
		t.Helper()
		out := d.a.CLI(t, "lint", age)
		var r diffResult
		if json.Unmarshal([]byte(out.Stdout), &r) != nil || strings.TrimSuffix(r.State+":"+r.Reason, ":") != want {
			t.Fatalf("want %s, got %+v", want, out)
		}
	}
	state("tested")
	moved := corpusCase{"fixed", strings.Replace(fixed.text, "03-01", "03-02", 1)}
	suite(moved)
	state("compiled:tests_changed")
	if r := d.test(t, 0, age); r.Suite == first.Suite || r.Result == first.Result {
		t.Fatal("the hashes ignore the suite")
	}

	// An invalid suite needs no connection and never echoes a value.
	offline := d.a
	offline.Env = []string{"BOX35=unused", "TWIN35=unused"}
	suite(corpusCase{"fixed", "call: {arguments: {born: NEVER_LOG_35, when: 1}}\nobserve: {return: true, tables: [dbo.Filled]}"})
	out = offline.CLI(t, d.config("test", age)...)
	var r diffResult
	if json.Unmarshal([]byte(out.Stdout), &r) != nil || out.Code != 6 || len(r.Cases) != 0 || !slices.Contains(r.Reasons, "invalid_suite") {
		t.Fatalf("%+v", out)
	}
	for _, code := range []string{"literal_type", "observation_not_supported", "missing_argument"} {
		if !strings.Contains(out.Stdout, `"`+code+`"`) {
			t.Errorf("no finding %s in %s", code, out.Stdout)
		}
	}
	suite(fixed)
	d.test(t, 0, age)

	// Every type as a return value, a parameter and a column.
	all := corpusCase{name: "nulls", text: "fixture: {dbo.Everything: [{id: 1"}
	full := corpusCase{name: "values", text: "fixture: {dbo.Everything: [{id: 1"}
	nulls, values := "", ""
	for i, w := range slices.Concat(wireTypes, longTypes) {
		object := "dbo.fn_r_" + w.name
		d.compile(t, object, d.header(t, object)+"BEGIN\n  RETURN V;\nEND;")
		cases := []corpusCase{{"null", "call: {arguments: {v: null}}"}}
		for n, v := range w.values {
			cases = append(cases, corpusCase{fmt.Sprint("v", n), "call: {arguments: {v: " + v + "}}"})
		}
		d.a.Write(t, object, "tests/cases.yaml", suiteText(object, nil, cases))
		if out := d.a.CLI(t, d.config("test", object)...); out.Code != 0 {
			t.Errorf("%s: %+v", w.typ, out)
		}
		if i >= len(wireTypes) {
			continue
		}
		sep := ", "
		if i == 0 {
			sep = ""
		}
		all.text += ", c_" + w.name + ": null"
		full.text += ", c_" + w.name + ": " + w.values[0]
		nulls += sep + "p_" + w.name + ": null"
		values += sep + "p_" + w.name + ": " + w.values[len(w.values)-1]
	}
	all.text += "}]}\ncall: {arguments: {" + nulls + "}}"
	full.text += "}]}\ncall: {arguments: {" + values + "}}"
	d.compile(t, "dbo.fn_all", d.header(t, "dbo.fn_all")+"  N INT;\nBEGIN\n  SELECT COUNT(*) INTO N FROM \"Everything\";\n  RETURN N;\nEND;")
	d.a.Write(t, "dbo.fn_all", "tests/cases.yaml", suiteText("dbo.fn_all", nil, []corpusCase{all, full}))
	d.test(t, 0, "dbo.fn_all")

	// Rows that a case did not bring are never counted in.
	d.dm.Admin(t, `INSERT INTO "DBARK_SANDBOX"."Everything"("id") VALUES(7);`)
	refused(3, d.a, "", "test", "dbo.fn_all")
	d.dm.Admin(t, `DELETE FROM "DBARK_SANDBOX"."Everything";`)
	d.test(t, 0, "dbo.fn_all")
	d.dm.Admin(t, `CREATE TABLE "DBARK_SANDBOX"."FOREIGN"(A INT);`)
	refused(3, d.a, "did not register", "test", age)
	d.dm.Admin(t, `DROP TABLE "DBARK_SANDBOX"."FOREIGN";`)
	d.dm.Admin(t, `CREATE OR REPLACE FUNCTION "DBARK_SANDBOX"."fn_age"(BORN TIMESTAMP(3), NOW TIMESTAMP(3)) RETURN INT AS BEGIN RETURN 2; END;
/`)
	refused(3, d.a, "prog compile again", "test", age)
	d.compile(t, age, goodAge)
	d.test(t, 0, age)
	d.dm.Admin(t, `GRANT SELECT ON DBARK_BUSINESS.DBARK_WITNESS TO DBARK_SANDBOX;`)
	refused(7, d.a, "", "test", age)
	d.dm.Admin(t, `REVOKE SELECT ON DBARK_BUSINESS.DBARK_WITNESS FROM DBARK_SANDBOX;`)

	// The twin has to hold what was inspected, in the database registered.
	d.db.SQL(t, "USE twin35\nGO\nALTER FUNCTION dbo.fn_age(@born datetime2(3), @now datetime2(3)) RETURNS int AS BEGIN RETURN 2 END")
	refused(3, d.a, "does not hold the inspected definition", "test", age)
	d.db.SQL(t, "ALTER DATABASE twin35 SET SINGLE_USER WITH ROLLBACK IMMEDIATE")
	d.restore(t, "twin35")
	refused(7, d.a, "not the registered one", "test", age)
	out = at(operator, twinURL).CLI(t, d.config("twin", "init")...)
	if out.Code != 0 {
		t.Fatalf("%+v", out)
	}
	state("compiled:twin_changed")
	d.test(t, 0, age)
}
