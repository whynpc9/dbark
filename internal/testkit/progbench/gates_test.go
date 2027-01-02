package progbench

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// An in-memory comparison checks the wire contract. It produces no receipt.
type scalarSide []difftest.Result

func (scalarSide) Begin(context.Context) error { return nil }
func (scalarSide) End(context.Context) error   { return nil }
func (s scalarSide) Run(_ context.Context, c difftest.Call) (difftest.Outcome, error) {
	return difftest.Outcome{Arguments: c.Arguments, Rows: c.Rows, Results: s}, nil
}

func TestCurrentReportOnly(t *testing.T) {
	source := "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN RETURN 5 END"
	input := Input{Kind: "function", StableID: hash("subject"), SourceHash: hash(source), Draft: Files{
		"target.sql":   []byte("draft"),
		"tests/a.yaml": []byte("format_version: 1\nobject: dbo.f\ncases:\n- name: five\n  call: {arguments: {}}\n  observe: {return: true, error: true}\n"),
	}}
	c := difftest.Contract{StableID: input.StableID, Schema: "dbo", Name: "f", Target: "f", TargetSHA256: hash("draft"),
		Outline: outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: source}),
		Returns: difftest.Field{Column: catalog.Column{Name: "r", Type: "int"}}, Twin: hash("test-db"), Sandbox: hash("sandbox")}
	suite := c.Parse(map[string][]byte{"tests/a.yaml": input.Draft["tests/a.yaml"]}, nil, input.Draft.SuiteHash())
	if len(suite.Findings) != 0 {
		t.Fatal("bad test suite", suite.Findings[0].Code)
	}
	for _, test := range []struct {
		value   int64
		verdict string
		exit    int
	}{{5, "equal", 0}, {6, "differ", 6}} {
		side := difftest.Result{Value: test.value}
		r, err := c.Run(t.Context(), suite, nil, scalarSide{{Value: int64(5)}}, scalarSide{side, side})
		if err != nil {
			t.Fatal(err)
		}
		r.Inputs = workspace.Inputs{workspace.InSource: r.SourceSHA256, workspace.InTarget: r.TargetSHA256,
			workspace.InTwin: r.Twin, workspace.InSandbox: r.Sandbox, workspace.InTests: r.SuiteHash}
		line := map[string]any{"status": r.Status, "state": r.Status, "stable_id": r.StableID, "test_suite_hash": r.SuiteHash,
			"test_result_hash": r.ResultHash, "source_side": r.SourceSide, "coverage_basis": r.Coverage.Basis, "coverage": r.Coverage.Status, "cases": r.Cases}
		b := string(encoded(t, line))
		g, current, err := input.Inspect("test", test.exit, b, encoded(t, r))
		if err != nil || g.Tested() != (test.exit == 0) {
			t.Fatalf("rejected current result: %v", err)
		}
		oracle := []byte(`{"five":{"kind":"value","value":"5"}}`)
		if got := Oracle(g, current, oracle); got != test.verdict {
			t.Fatalf("%s, want %s", got, test.verdict)
		}
		if got := Oracle(g, current, []byte(`{"five":{"kind":"value","value":"6"}}`)); got != "not_comparable" {
			t.Fatal("invalid source accepted")
		}
		changed := input
		changed.Draft = maps.Clone(input.Draft)
		changed.Draft["tests/added.yaml"] = []byte("untested")
		if _, _, err := changed.Inspect("test", test.exit, b, encoded(t, r)); err == nil {
			t.Fatal("different suite")
		}
		if _, _, err := input.Inspect("test", 6-test.exit, b, encoded(t, r)); err == nil {
			t.Fatal("wrong exit")
		}
		for _, key := range []string{workspace.InTarget, workspace.InSource, workspace.InSandbox, workspace.InWaivers, workspace.InConsents, workspace.InTests} {
			altered := r
			altered.Inputs = maps.Clone(r.Inputs)
			altered.Inputs[key] = artifact.SHA256([]byte("stale"))
			if _, _, err := input.Inspect("test", test.exit, b, encoded(t, altered)); err == nil {
				t.Error("stale input", key)
			}
		}
		current.Cases[0].Target = current.Cases[0].Target[:1]
		if Oracle(g, current, oracle) != "not_comparable" {
			t.Fatal("partial repetitions")
		}
	}
}

func TestFindingsAreProjected(t *testing.T) {
	in := Input{StableID: hash("task")}
	line := map[string]any{"status": "compile_failed", "stable_id": in.StableID, "findings": []any{map[string]any{
		"code": "server_error_-999", "line": 2, "column": 4, "name": "private", "hint": "private", "file": "private"}}}
	g, _, err := in.Inspect("compile", 6, string(encoded(t, line)), nil)
	if err != nil || g.Tested() || len(g.Findings) != 1 || strings.Contains(string(encoded(t, g)), "private") {
		t.Fatal("diagnostic leak")
	}
	line["status"] = "compiled"
	if _, _, err := in.Inspect("compile", 6, string(encoded(t, line)), nil); err == nil {
		t.Fatal("status mismatch")
	}
	if _, _, err := in.Inspect("compile", 0, string(encoded(t, line)), nil); err == nil {
		t.Fatal("ignored findings")
	}
}
