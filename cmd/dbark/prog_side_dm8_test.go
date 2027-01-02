//go:build dm8

package main_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

type sideResult struct {
	Status, State, Reason string
	Diagnostic            bool `json:"diagnostic_only"`
	Side                  string
	Basis                 string `json:"coverage_basis"`
	Cases                 []struct{ Name, Outcome, Category, Reason string }
	Report                string `json:"result_file"`
}

func (r sideResult) outcome(name string) string {
	for _, k := range r.Cases {
		if k.Name == name {
			return strings.Trim(k.Outcome+" "+k.Category+" "+k.Reason, " ")
		}
	}
	return "missing"
}

// only is the agent with one credential. The other one cannot be resolved,
// so touching that side would fail the command.
func (d *diffRun) only(side string) testkit.Agent {
	a := d.a
	a.Env = []string{map[string]string{"source": "BOX35", "target": "TWIN35"}[side] + "="}
	for _, e := range d.a.Env {
		if strings.HasPrefix(e, map[string]string{"source": "TWIN35=", "target": "BOX35="}[side]) {
			a.Env = append(a.Env, e)
		}
	}
	return a
}

// diagnose runs one side and checks that it is never taken for a test.
func (d *diffRun) diagnose(t *testing.T, code int, a testkit.Agent, side, object string) sideResult {
	t.Helper()
	dir := d.a.Workspace(t, object)
	report, _ := os.ReadFile(filepath.Join(dir, "results/test.json"))
	before := d.evidence(t, dir)
	out := a.CLI(t, d.config("test", object, "--side", side)...)
	var r sideResult
	if out.Code != code || json.Unmarshal([]byte(out.Stdout), &r) != nil {
		t.Fatalf("%s %s: want %d, got %+v", side, object, code, out)
	}
	if !r.Diagnostic || r.Side != side || r.Basis != "declared_single_side" || r.Report != "results/diagnosis_"+side+".json" || r.Status == "tested" ||
		strings.Contains(out.Stdout, "verdict") || strings.Contains(out.Stdout, "test_result_hash") || strings.Contains(out.Stdout, `"equal"`) {
		t.Fatalf("%s: looks like a test: %s", side, out.Stdout)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "results/test.json"))
	if string(after) != string(report) || d.evidence(t, dir) != before {
		t.Fatalf("%s: the evidence of %s changed", side, object)
	}
	if st, err := os.Stat(filepath.Join(dir, r.Report)); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("diagnosis file", st, err)
	}
	return r
}

// evidence, with its times, is what #37 and the queue rely on.
func (d *diffRun) evidence(t *testing.T, dir string) string {
	t.Helper()
	var m struct {
		Data struct {
			State    string
			Evidence json.RawMessage
		}
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "meta.json"))), &m); err != nil || len(m.Data.Evidence) < 10 {
		t.Fatal("no evidence", err)
	}
	return m.Data.State + string(m.Data.Evidence)
}

func corpusEntry(name string) corpusObject {
	return corpus[slices.IndexFunc(corpus, func(o corpusObject) bool { return o.name == name })]
}

// sides starts with the whole corpus tested and leaves it like that.
func (d *diffRun) sides(t *testing.T) {
	t.Helper()
	const open, share, band = "dbo.fn_open", "dbo.fn_share", "dbo.fn_band"
	// This configuration does not even declare a sandbox or witness.
	minimal := strings.Replace(readFile(t, filepath.Join(d.dir, "migration.yaml")), progAccounts, "programs:\n", 1)
	if strings.Contains(minimal, "BOX35") || strings.Contains(minimal, "WIT35") {
		t.Fatal("source-only configuration still contains target accounts")
	}
	writeFile(t, filepath.Join(d.dir, "source-only.yaml"), []byte(minimal))
	single := d.only("source")
	for _, side := range []string{"source", "target", "both"} {
		out := single.CLI(t, "test", open, "--config", "source-only.yaml", "--side", side)
		if side == "source" && (out.Code != 0 || !strings.Contains(out.Stdout, `"status":"diagnosed"`)) || side != "source" && out.Code != 2 {
			t.Fatalf("twin configuration, side %s: %+v", side, out)
		}
	}
	refused := func(code int, a testkit.Agent, side, object, want string) {
		t.Helper()
		if out := a.CLI(t, d.config("test", object, "--side", side)...); out.Code != code || out.Stdout != "" || !strings.Contains(out.Stderr, want) {
			t.Fatalf("%s %s: want %d %q, got %+v", side, object, code, want, out)
		}
	}
	for _, side := range []string{"source", "target"} {
		a := d.only(side)
		// Fixtures, a called function and an identity column on each side alone.
		if r := d.diagnose(t, 0, a, side, open); r.Status != "diagnosed" || r.State != "tested" || r.outcome("mixed") != "value" {
			t.Fatalf("%+v", r)
		}
		if r := d.diagnose(t, 0, a, side, share); r.outcome("by-zero") != "error divide_by_zero" {
			t.Fatalf("%+v", r)
		}
		// A full test needs both, and its failure to start changes nothing.
		for _, args := range [][]string{{"test", open}, {"test", open, "--side", "both"}} {
			if out := a.CLI(t, d.config(args...)...); out.Code == 0 || out.Stdout != "" {
				t.Fatalf("%s only: %+v", side, out)
			}
		}
		if r := d.diagnose(t, 0, a, side, open); r.State != "tested" {
			t.Fatalf("%+v", r)
		}
	}
	if out := d.a.CLI(t, d.config("test", open, "--side", "both")...); out.Code != 0 || !strings.Contains(out.Stdout, `"test_result_hash"`) {
		t.Fatalf("explicit both: %+v", out)
	}

	// Each side keeps its own gates and ignores the trouble of the other.
	production := d.only("source")
	production.Env = []string{"TWIN35=" + d.src}
	refused(7, production, "source", open, "is the production source")
	d.dm.Admin(t, `GRANT SELECT ON DBARK_BUSINESS.DBARK_WITNESS TO DBARK_SANDBOX;`)
	refused(7, d.only("target"), "target", open, "")
	d.diagnose(t, 0, d.only("source"), "source", open)
	d.dm.Admin(t, `REVOKE SELECT ON DBARK_BUSINESS.DBARK_WITNESS FROM DBARK_SANDBOX;`)
	d.dm.Admin(t, `INSERT INTO "DBARK_SANDBOX"."Lines"("customer","state","sold") VALUES(7,'x',SYSDATE);`)
	refused(3, d.only("target"), "target", open, "")
	d.diagnose(t, 0, d.only("source"), "source", open)
	d.dm.Admin(t, `DELETE FROM "DBARK_SANDBOX"."Lines";`)
	d.db.SQL(t, "USE twin35\nGO\nALTER FUNCTION dbo.fn_share(@part int, @total int) RETURNS decimal(9,2) AS BEGIN RETURN 2 END")
	refused(3, d.only("source"), "source", share, "does not hold the inspected definition")
	d.diagnose(t, 0, d.only("target"), "target", share)
	d.db.SQL(t, "USE twin35\nGO\n"+strings.Replace(corpusEntry(share).source, "CREATE FUNCTION", "ALTER FUNCTION", 1))

	// Another agent's object stays its own.
	holder, _, out := d.a.Next(t, "holder", share)
	if out.Code != 0 {
		t.Fatalf("%+v", out)
	}
	if out := d.a.CLI(t, d.config("test", share, "--side", "source")...); out.Code != 3 || !strings.Contains(out.Stdout, "claimed_by_other") {
		t.Fatalf("%+v", out)
	}
	if out := holder.Gate(t, "release", share); out.Code != 0 {
		t.Fatalf("%+v", out)
	}

	// The source can answer before there is a translation. The target cannot.
	d.a.Write(t, share, "target.sql", "-- to do\n")
	if r := d.diagnose(t, 0, d.only("source"), "source", share); r.State != "drafting" {
		t.Fatalf("%+v", r)
	}
	if out := d.only("target").CLI(t, d.config("test", share, "--side", "target")...); out.Code != 3 || out.Stdout != "" || !strings.Contains(out.Stderr, "prog compile first") {
		t.Fatalf("%+v", out)
	}

	// A wrong translation runs well on its own side. That promotes nothing.
	wrong := corpusEntry(share)
	d.compile(t, share, strings.Replace(wrong.good, wrong.mutants[0].old, wrong.mutants[0].new, 1))
	for _, side := range []string{"source", "target"} {
		if r := d.diagnose(t, 0, d.only(side), side, share); r.Status != "diagnosed" || r.State != "compiled" || r.Reason != "test_not_run" {
			t.Fatalf("%s promoted: %+v", side, r)
		}
	}
	d.test(t, 6, share)
	if r := d.diagnose(t, 0, d.only("target"), "target", share); r.State != "compiled" || r.Reason != "test_failed" {
		t.Fatalf("%+v", r)
	}
	d.compile(t, share, wrong.good)
	d.test(t, 0, share)

	// A runaway function ends its own side only.
	endless := corpusEntry(band)
	m := endless.mutants[len(endless.mutants)-1]
	d.compile(t, band, strings.Replace(endless.good, m.old, m.new, 1))
	if r := d.diagnose(t, 6, d.only("target"), "target", band); r.Status != "diagnosis_incomplete" || r.outcome("none") != "target_timeout" || r.outcome("at-90") != "not_run" {
		t.Fatalf("%+v", r)
	}
	d.diagnose(t, 0, d.only("source"), "source", band)
	d.compile(t, band, endless.good)
	d.test(t, 0, band)
}

// sensitive checks the reports of a workspace that may hold real rows.
func (d *diffRun) sensitive(t *testing.T) {
	t.Helper()
	const open, marker = "dbo.fn_open", "73519.2468"
	o := corpusEntry(open)
	dir := d.a.Workspace(t, open)
	write := func(name, text string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	d.private = append(d.private, marker)
	cases := slices.Clone(o.cases)
	for i := range cases {
		cases[i].text = strings.Replace(cases[i].text, "amount: 100,", "amount: "+marker+",", 1)
		cases[i].text = strings.Replace(cases[i].text, "rate: 0.25", "rate: 0", 1)
	}
	suite := suiteText(open, d.branches(t, open), cases)
	write("target.sql", o.good, 0600)
	write("tests/cases.yaml", suite, 0600)
	env := append(slices.Clone(d.env), "KEY35="+base64.StdEncoding.EncodeToString(make([]byte, 32)))
	out := d.bin.RunTTY(t, d.dir, env, "confirm real sample rows: ", "[dbo].[fn_open]", "prog", "workspace", "sample", open, "--config", "migration.yaml", "--reason", "edge case")
	d.check(t, out)
	if out.Code != 0 {
		t.Fatalf("%+v", out)
	}
	if out := d.a.CLI(t, d.config("compile", open)...); out.Code != 0 {
		t.Fatalf("%+v", out)
	}
	clean := func(name string) {
		t.Helper()
		text := readFile(t, filepath.Join(dir, name))
		if !strings.Contains(text, `"values_withheld": true`) || strings.Contains(text, marker) || strings.Contains(text, `"value":`) || strings.Contains(text, `"message":`) {
			t.Fatalf("%s holds a value", name)
		}
	}
	d.test(t, 0, open)
	clean("results/test.json")
	for _, side := range []string{"source", "target"} {
		d.diagnose(t, 0, d.only(side), side, open)
		clean("results/diagnosis_" + side + ".json")
	}
	// A readable suite stops everything, and its mode stays as it is.
	write("tests/cases.yaml", suite, 0644)
	for _, side := range []string{"source", "target", "both"} {
		if out := d.a.CLI(t, d.config("test", open, "--side", side)...); out.Code != 7 || !strings.Contains(out.Stderr, "0600") {
			t.Fatalf("%s: %+v", side, out)
		}
	}
	if st, err := os.Stat(filepath.Join(dir, "tests/cases.yaml")); err != nil || st.Mode().Perm() != 0644 {
		t.Fatal(st, err)
	}
	write("tests/cases.yaml", suite, 0600)
	d.test(t, 0, open)
}
