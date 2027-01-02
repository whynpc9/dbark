package difftest

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

const triggerSuite = `format_version: 3
object: dbo.tr_lines
cases:
- name: changed
  fixture:
    dbo.Lines: [{id: 1, note: secret-value}, {id: 2, note: null}]
  call:
    dml: [{op: update, table: dbo.Lines, set: {note: null}, all: true, affected: 2}]
  observe: {tables: [dbo.Lines, dbo.Audit], error: true}
`

func triggerContract() *Contract {
	tr := triggerFixture()
	tr.Events = []string{"update"}
	tr.SettingsHash = artifact.SHA256([]byte("settings"))
	q := outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: "CREATE TRIGGER dbo.tr_lines ON dbo.Lines AFTER UPDATE AS INSERT dbo.Audit(id) SELECT id FROM inserted"})
	c := &Contract{StableID: "tr", Schema: "dbo", Name: "tr_lines", Trigger: tr, Outline: q, Tables: []Table{
		tr.Parent, {StableID: "audit", Schema: "dbo", Name: "Audit", Columns: tr.Parent.Columns[:1]},
	}}
	c.TargetSHA256, c.Sandbox, c.Twin = artifact.SHA256([]byte("target")), artifact.SHA256([]byte("box")), artifact.SHA256([]byte("twin"))
	return c
}

func triggerResult(int) Result {
	a, b := []Digest{sampleDigest("lines", 2), sampleDigest("empty", 0)}, []Digest{sampleDigest("changed", 2), sampleDigest("log", 2)}
	return Result{Procedure: &Effects{Before: a, After: b, Durable: a, Transaction: Open, Isolation: Reset, Affected: []int64{2}}}
}

func TestTriggerSuiteV3Only(t *testing.T) {
	c := triggerContract()
	if s := parseProcedure(c, triggerSuite); len(s.Findings) != 0 || len(s.Cases) != 1 || len(s.Cases[0].call().DML) != 1 {
		t.Fatal(codes(s))
	}
	for _, pair := range [][2]string{
		{"format_version: 3", "format_version: 2"}, {"dbo.tr_lines", "tr_lines"}, {"dbo.tr_lines", "dbo.tr_other"}, {"dml:", "arguments:"},
		{"tables: [dbo.Lines, dbo.Audit]", "tables: [dbo.Lines]"}, {"tables: [dbo.Lines, dbo.Audit]", "tables: [dbo.Lines, dbo.Lines]"},
		{"error: true", "error: false"}, {", error: true", ""}, {"error: true", "error: true, return: true"}, {"error: true", "error: true, result_sets: []"},
		{"error: true", "error: true, out_params: true"}, {"error: true", "error: true, rowcount: true"},
		{"  observe:", "  nondeterministic: {return: reason}\n  observe:"}, {"set: {note: null}", "set: {id: null}"},
	} {
		if s := parseProcedure(c, strings.Replace(triggerSuite, pair[0], pair[1], 1)); len(s.Findings) == 0 {
			t.Error("accepted", pair)
		}
	}
	c.Trigger.FunctionID = "standalone"
	c.Trigger.QualifiedName = "dbo.tr_lines on dbo.Lines"
	if s := parseProcedure(c, triggerSuite); len(s.Findings) == 0 {
		t.Fatal("ambiguous trigger name")
	}
	for _, name := range []string{c.Trigger.QualifiedName, c.StableID} {
		if s := parseProcedure(c, strings.Replace(triggerSuite, "dbo.tr_lines", name, 1)); len(s.Findings) > 0 {
			t.Fatal(codes(s))
		}
	}
}

func TestTriggerOldRulesCannotAuthorizeRelease(t *testing.T) {
	c := triggerContract()
	r := runProc(t, c, parseProcedure(c, triggerSuite), triggerResult, triggerResult)
	if r.FormatVersion != 4 || DiagnosisVersion != 4 || RulesVersion != 5 || r.Rules != "prog_difftest_v5" || !r.Verifiable() {
		t.Fatal("current trigger rules")
	}
	r.Rules = "prog_difftest_v4"
	if r.seal() != nil || !r.ValidHash() || r.Verifiable() {
		t.Fatal("re-sealed v4 observations satisfied the v5 gate")
	}
}

func TestTriggerEvidence(t *testing.T) {
	c := triggerContract()
	s := parseProcedure(c, triggerSuite)
	ok := runProc(t, c, s, triggerResult, triggerResult)
	if !ok.Verifiable() || !slices.Equal(ok.Cases[0].Executed, []StatementCount{{"update", 2}}) || !slices.Equal(ok.Trigger.Tables, []string{"parent", "audit"}) {
		t.Fatal(ok.Reasons, ok.Cases[0].Reason)
	}
	if ok.Trigger.SettingsHash != c.Trigger.SettingsHash {
		t.Fatal("lost source settings")
	}
	c.Trigger.SettingsHash = artifact.SHA256([]byte("changed"))
	if r := runProc(t, c, s, triggerResult, triggerResult); r.ResultHash == ok.ResultHash {
		t.Error("unbound settings")
	}
	for _, test := range []struct {
		name   string
		change func(*Effects)
	}{
		{"row instead of statement", func(e *Effects) { e.After[1] = sampleDigest("wrong", 3) }},
		{"missed one row", func(e *Effects) { e.After[1] = sampleDigest("missing", 1) }},
		{"old instead of new", func(e *Effects) { e.After[1] = sampleDigest("old", 2) }},
		{"no effects proof", func(e *Effects) { e.After = nil }},
		{"committed", func(e *Effects) { e.Transaction = Committed }},
		{"rolled back without error", func(e *Effects) { e.Transaction = RolledBack }},
		{"doomed without error", func(e *Effects) { e.Transaction = Doomed }},
		{"same rows after commit", func(e *Effects) { e.Durable = e.After }},
		{"extra result", func(e *Effects) { e.Sets = []Set{{}} }},
		{"missing count", func(e *Effects) { e.Affected = nil }},
		{"lower count", func(e *Effects) { e.Affected = []int64{1} }},
		{"higher count", func(e *Effects) { e.Affected = []int64{3} }},
		{"extra count", func(e *Effects) { e.Affected = []int64{2, 2} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			mutant := func(i int) Result { r := triggerResult(i); test.change(r.Procedure); return r }
			for _, pair := range [][2]func(int) Result{{triggerResult, mutant}, {mutant, triggerResult}} {
				r := runProc(t, c, s, pair[0], pair[1])
				if r.Passed() || r.Verifiable() || !slices.Contains(r.Reasons, "multirow_dml_required") || r.Cases[0].Difference != nil {
					t.Fatal("mutation reached the gate")
				}
			}
		})
	}
	for _, n := range []int64{1, 3} {
		misreported := func(i int) Result { r := triggerResult(i); r.Procedure.Affected = []int64{n}; return r }
		if r := runProc(t, c, s, misreported, misreported); r.Passed() || r.Cases[0].Reason != "source_affected_rows_differ" {
			t.Error("matching statement count lies")
		}
	}
	failed := func(i int) Result {
		r := triggerResult(i)
		r.Procedure.Affected = nil
		r.Failure = &Failure{Category: Constraint, Message: "private-message"}
		return r
	}
	if r := runProc(t, c, s, failed, failed); r.Passed() || r.Cases[0].Verdict != Equal || !slices.Contains(r.Reasons, "multirow_dml_required") {
		t.Error("all-error suite")
	}
	multi := strings.Replace(triggerSuite, "all: true, affected: 2}", "where: {id: 1}, affected: 1}, {op: update, table: dbo.Lines, set: {note: null}, where: {id: 2}, affected: 1}", 1)
	split := func(i int) Result { r := triggerResult(i); r.Procedure.Affected = []int64{1, 1}; return r }
	if r := runProc(t, c, parseProcedure(c, multi), split, split); r.Passed() || !slices.Equal(r.Reasons, []string{"multirow_dml_required"}) {
		t.Error("two separate single-row statements")
	}
	ok.Cases[0].Executed[0].Affected = 1
	if ok.ValidHash() || ok.seal() != nil || ok.Verifiable() {
		t.Error("resealed missing multirow evidence")
	}
	c.Private = true
	r := runProc(t, c, s, triggerResult, triggerResult)
	raw, _ := json.Marshal(r)
	if !r.Verifiable() || strings.Contains(string(raw), "secret-value") || r.Cases[0].Source[0].Effects != nil {
		t.Fatal("sensitive evidence")
	}
}

func TestTriggerResealedObservations(t *testing.T) {
	c := triggerContract()
	s := parseProcedure(c, triggerSuite)
	for _, private := range []bool{true, false} {
		c.Private = private
		for _, mutate := range []func(*Report){
			func(r *Report) { r.Twin = "" },
			func(r *Report) { r.Sandbox = "" },
			func(r *Report) { r.ReadonlyApproval = r.Twin },
			func(r *Report) { r.Withheld = !r.Withheld },
			func(r *Report) {
				for _, side := range [][]Observed{r.Cases[0].Source, r.Cases[0].Target} {
					for i := range side {
						side[i].Message = "private-message"
					}
				}
			},
			func(r *Report) {
				for _, side := range [][]Observed{r.Cases[0].Source, r.Cases[0].Target} {
					for i := range side {
						if !private {
							side[i].Effects.Transaction = RolledBack
							side[i].Effects.RolledBack = true
						} else {
							side[i].Effects = &EffectSummary{}
						}
					}
				}
			},
		} {
			r := runProc(t, c, s, triggerResult, triggerResult)
			if !r.Verifiable() {
				t.Fatal("invalid reference result")
			}
			mutate(&r)
			if r.seal() != nil || r.Verifiable() {
				t.Fatal("invalid observations passed after resealing")
			}
		}
	}
}

func TestTriggerNoProduction(t *testing.T) {
	c := triggerContract()
	s := parseProcedure(c, triggerSuite)
	src := guarded{&fake{ways: 1, call: triggerResult}, artifact.SHA256([]byte("approval"))}
	if _, err := c.Run(t.Context(), s, nil, src, &fake{ways: 1, call: triggerResult}); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal("production run")
	}
	if _, err := c.Diagnose(t.Context(), s, SourceOnly, src); !errors.Is(err, artifact.ErrInvalid) || src.calls != 0 {
		t.Fatal("production diagnosis")
	}
}

func TestTriggerPersistedEvidenceClosed(t *testing.T) {
	c := triggerContract()
	s := parseProcedure(c, triggerSuite)
	for name, mutate := range map[string]func(*Report){
		"missing effect": func(r *Report) { r.Cases[0].Target[1].Effects = nil },
		"one invocation": func(r *Report) { r.Cases[0].Target = r.Cases[0].Target[:1] },
		"kind":           func(r *Report) { r.Cases[0].Source[0].Kind = "procedure" },
		"count":          func(r *Report) { r.Cases[0].Target[0].Effects.Affected[0] = 1 },
		"state":          func(r *Report) { r.Cases[0].Target[1].Effects.Tables[1] = sampleDigest("other", 2) },
		"missing digest": func(r *Report) {
			for _, v := range [][]Observed{r.Cases[0].Source, r.Cases[0].Target} {
				for _, a := range v {
					a.Effects.Tables[1].Hash = ""
				}
			}
		},
		"unproved commit": func(r *Report) {
			for _, v := range [][]Observed{r.Cases[0].Source, r.Cases[0].Target} {
				for _, a := range v {
					a.Effects.Transaction = Committed
				}
			}
		},
		"wrong result": func(r *Report) {
			for _, v := range [][]Observed{r.Cases[0].Source, r.Cases[0].Target} {
				for _, a := range v {
					a.Effects.Out = []string{"output"}
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := runProc(t, c, s, triggerResult, triggerResult)
			mutate(&r)
			if r.seal() != nil || r.Verifiable() {
				t.Fatal("invalid trigger report accepted after reseal")
			}
		})
	}
}
