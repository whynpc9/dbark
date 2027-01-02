package difftest

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

func procedureContract() *Contract {
	q := outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: "CREATE PROCEDURE dbo.p @a int OUTPUT AS BEGIN SET @a=1; END"})
	c := contract()
	c.Outline = q
	c.Procedure = &Procedure{Writes: true, CountParams: []string{"a"}}
	c.Name = "p"
	c.Parameters = c.Parameters[:1]
	c.Parameters[0].Output = true
	c.Returns = Field{}
	c.Tables[0].Columns = c.Tables[0].Columns[:2]
	c.TargetSHA256 = artifact.SHA256([]byte("target"))
	c.Twin = artifact.SHA256([]byte("twin"))
	c.Sandbox = artifact.SHA256([]byte("sandbox"))
	return c
}

const procSuite = `format_version: 2
object: dbo.p
cases:
- name: a
  call: {arguments: {a: 1}}
  observe: {out_params: [a], tables: [dbo.T], result_sets: [ordered, {order: multiset}], rowcount: {out_param: a}, error: true}
`

func parseProcedure(c *Contract, text string) Suite {
	return c.Parse(map[string][]byte{"tests/test.yaml": []byte(text)}, nil, artifact.SHA256([]byte(text)))
}

func TestProcedureObserve(t *testing.T) {
	c := procedureContract()
	if s := parseProcedure(c, procSuite); len(s.Findings) > 0 || len(s.Cases) != 1 || s.Cases[0].CountParam != "a" || !slices.Equal(s.Cases[0].Sets, []string{Ordered, Multiset}) {
		t.Fatal(codes(s))
	}
	for _, change := range [][2]string{
		{"format_version: 2", "format_version: 1"}, {"arguments: {a: 1}", "arguments: {}"}, {"out_params: [a]", "out_params: []"},
		{"out_params: [a]", "out_params: [x]"}, {"tables: [dbo.T]", "tables: []"}, {"tables: [dbo.T]", "tables: [dbo.U]"},
		{"ordered,", "unknown,"}, {"[ordered, {order: multiset}]", "true"}, {"rowcount: {out_param: a}, ", ""},
		{"{out_param: a}", "true"}, {"out_param: a", "out_param: other"}, {"error: true", "error: false"}, {"error: true", "error: {message: '  '}"},
		{"error: true", "return: true"}, {"error: true", "error: true, return: true"}, {"  observe:", "  nondeterministic: {return: time}\n  observe:"},
	} {
		if s := parseProcedure(c, strings.Replace(procSuite, change[0], change[1], 1)); len(s.Findings) == 0 {
			t.Error("incomplete observe accepted", change[0])
		}
	}
}

func sampleDigest(s string, n int64) Digest {
	return Digest{Schema: artifact.SHA256([]byte("schema")), Count: n, Hash: artifact.SHA256([]byte(s))}
}

func procedureResult() Result {
	a, b := sampleDigest("a", 2), sampleDigest("b", 2)
	n := int64(1)
	return Result{Procedure: &Effects{Out: []any{int64(1)}, Sets: []Set{{Ordered: a, Multiset: b}, {Ordered: a, Multiset: b}}, RowCount: &n,
		Transaction: Open, Isolation: Reset, Before: []Digest{a}, After: []Digest{b}, Durable: []Digest{a}}}
}

func runProc(t *testing.T, c *Contract, s Suite, left, right func(int) Result) Report {
	t.Helper()
	r, err := c.Run(t.Context(), s, nil, &fake{ways: 1, call: left}, &fake{ways: 1, call: right})
	if err != nil || len(r.Cases) != 1 || !r.ValidHash() {
		t.Fatal("bad report", err, r.Reasons)
	}
	return r
}

func TestProcedureProof(t *testing.T) {
	c := procedureContract()
	s := parseProcedure(c, procSuite)
	base := func(int) Result { return procedureResult() }
	if r := runProc(t, c, s, base, base); !r.Verifiable() {
		t.Fatal(r.Reasons, r.Cases[0].Reason)
	}
	for _, v := range []struct {
		name, reason string
		change       func(*Effects)
	}{
		{"extra set", "result_set_count_differs", func(e *Effects) { e.Sets = append(e.Sets, e.Sets[0]) }},
		{"count changed", "rowcount_differs", func(e *Effects) { e.Out[0] = int64(2) }},
		{"state", "table_state_differs", func(e *Effects) { e.After = e.Before }},
		{"transaction", "transaction_differs", func(e *Effects) { e.Transaction = RolledBack }},
		{"durable", "durable_state_differs", func(e *Effects) { e.Durable = e.After }},
		{"missing table proof", "target_incomplete_observation", func(e *Effects) { e.After = nil }},
		{"bad table digest", "target_incomplete_observation", func(e *Effects) { e.After[0].Hash = strings.Repeat("!", 64) }},
		{"different fixture", "initial_table_state_differs", func(e *Effects) { e.Before = e.After }},
		{"unknown isolation", "target_incomplete_observation", func(e *Effects) { e.Isolation = "" }},
		{"bad OUT type", "target_incomplete_observation", func(e *Effects) { e.Out[0] = "x" }},
		{"missing OUT", "target_incomplete_observation", func(e *Effects) { e.Out = nil }},
		{"ordered changed", "result_sets_differ", func(e *Effects) { e.Sets[0].Ordered = e.Sets[0].Multiset }},
		{"multiset changed", "result_sets_differ", func(e *Effects) { e.Sets[1].Multiset = e.Sets[1].Ordered }},
		{"ordering ignored in multiset", "", func(e *Effects) { e.Sets[1].Ordered = e.Sets[1].Multiset }},
	} {
		r := runProc(t, c, s, base, func(int) Result { r := procedureResult(); v.change(r.Procedure); return r })
		if r.Cases[0].Reason != v.reason || r.Passed() != (v.reason == "") {
			t.Errorf("%s: %s", v.name, r.Cases[0].Reason)
		}
	}
}

func TestProcedureFailures(t *testing.T) {
	c := procedureContract()
	s := parseProcedure(c, strings.Replace(procSuite, "error: true", "error: {message: match}", 1))
	bad := func(cat, msg, tx string, writes bool) func(int) Result {
		return func(n int) Result {
			r := procedureResult()
			r.Failure = &Failure{Category: cat, Message: msg, Code: "never expose"}
			e := r.Procedure
			e.Out, e.RowCount = nil, nil
			e.Transaction = tx
			if !writes {
				e.After = e.Before
			}
			if tx == Committed {
				e.Durable = e.After
			}
			return r
		}
	}
	left := bad(UserRaised, "source match", RolledBack, false)
	for _, item := range []struct {
		want  string
		right func(int) Result
	}{
		{"", bad(UserRaised, "match target", RolledBack, false)},
		{"error_message_differs", bad(UserRaised, "no", RolledBack, false)},
		{"error_differs", bad(Constraint, "match", RolledBack, false)},
		{"partial_writes_differ", bad(UserRaised, "match", Committed, true)},
		{"transaction_differs", bad(UserRaised, "match", Open, false)},
		{"target_permission", bad(Permission, "match", RolledBack, false)},
		{"target_raised_no_error", func(int) Result { return procedureResult() }},
	} {
		r := runProc(t, c, s, left, item.right)
		raw, _ := json.Marshal(r)
		if r.Cases[0].Reason != item.want || r.Passed() != (item.want == "") || r.Cases[0].Difference != nil || strings.Contains(string(raw), "match") || strings.Contains(string(raw), "never expose") {
			t.Error("error evidence", item.want, r.Cases[0].Reason)
		}
	}
}

func TestReleaseRequiresCompleteTestEvidence(t *testing.T) {
	c := procedureContract()
	s := parseProcedure(c, procSuite)
	good := func(int) Result { return procedureResult() }
	for name, change := range map[string]func(*Report){
		"wrong coverage": func(r *Report) { r.Coverage.Status = "unknown" },
		"missing branch": func(r *Report) { r.Coverage.Branches = append(r.Coverage.Branches, BranchCoverage{ID: "missing"}) },
		"missing default": func(r *Report) {
			r.Coverage.Defaults = append(r.Coverage.Defaults, DefaultCoverage{Parameter: "missing"})
		},
		"one side only":       func(r *Report) { r.Cases[0].Target = nil },
		"one repeat":          func(r *Report) { r.Cases[0].Source = r.Cases[0].Source[:1] },
		"contradictory count": func(r *Report) { r.Counts[string(Differ)] = 1 },
		"duplicate case":      func(r *Report) { r.Cases = append(r.Cases, r.Cases[0]); r.Counts[string(Equal)]++ },
	} {
		r := runProc(t, c, s, good, good)
		change(&r)
		if err := r.seal(); err != nil || r.Verifiable() {
			t.Error(name, err)
		}
	}
}

func TestMarkerAndTableEvidence(t *testing.T) {
	for _, v := range []struct {
		a, b int64
		want string
	}{{1, 1, Committed}, {1, 0, Open}, {0, 0, RolledBack}, {0, 1, ""}, {2, 0, ""}, {-1, -1, ""}} {
		got, err := Transaction(v.a, v.b)
		if got != v.want || (err != nil) != (v.want == "") {
			t.Error(v, err)
		}
	}
	table := procedureContract().Tables[0]
	scan := func(rows ...int64) func(func([]any) error) error {
		return func(add func([]any) error) error {
			for _, n := range rows {
				if err := add([]any{n, nil}); err != nil {
					return err
				}
			}
			return nil
		}
	}
	a, err := TableDigest(table, 3, scan(1, 2, 2))
	b, err2 := TableDigest(table, 3, scan(2, 1, 2))
	c, err3 := TableDigest(table, 3, scan(1, 1, 2))
	if err != nil || err2 != nil || err3 != nil || a != b || a == c {
		t.Fatal("multiset contract", err, err2, err3)
	}
	for _, n := range []int64{-1, 0, 1, MaxRows + 1} {
		if _, err := TableDigest(table, n, scan(1, 2)); !errors.Is(err, ErrObservation) {
			t.Fatal("unproven count accepted", n)
		}
	}
}

func approveObserved(t *testing.T, c *Contract, s Suite, d *Difference) {
	t.Helper()
	if d == nil {
		t.Fatal("missing scope")
	}
	p := disposition.Plan{FormatVersion: disposition.FormatVersion, Strategy: disposition.Translate, Reason: "known", Differences: []disposition.Difference{
		{ID: "integer_division", Case: "a", Reason: "examined", Impact: "one column", Hash: d.Hash, Observation: d.Observation},
	}}
	raw, _ := json.Marshal(p)
	proposal, err := disposition.Parse(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := disposition.Basis{Catalog: disposition.CatalogVersion, Route: disposition.Route, StableID: c.StableID, Source: c.Outline.SourceSHA256,
		Target: c.TargetSHA256, Context: artifact.SHA256(nil), Disposition: artifact.SHA256(raw), Profile: "profile", Rules: Rules, Suite: s.Hash, Twin: c.Twin, Sandbox: c.Sandbox}
	f, _ := disposition.Decode(nil, c.StableID)
	raw, err = f.Confirm(disposition.Request{Basis: b, Kind: disposition.Behavior, Item: "a", Scope: d.Hash, Report: artifact.SHA256(nil)}, "reviewer", "just this observation", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, err = disposition.Decode(raw, c.StableID)
	if err != nil {
		t.Fatal(err)
	}
	c.Review = Review{Proposal: proposal, Decisions: f, Basis: b}
}

func TestOnlyAnApprovedMeasuredDifferencePasses(t *testing.T) {
	c := procedureContract()
	s := parseProcedure(c, procSuite)
	base := func(int) Result { return procedureResult() }
	change := func(label string) func(int) Result {
		return func(int) Result {
			r := procedureResult()
			r.Procedure.Sets[1].Multiset = sampleDigest(label, 2)
			return r
		}
	}
	first := runProc(t, c, s, base, change("new"))
	if first.Passed() {
		t.Fatal("unapproved")
	}
	approveObserved(t, c, s, first.Cases[0].Difference)
	granted := runProc(t, c, s, base, change("new"))
	if !granted.Verifiable() || granted.Cases[0].Verdict != EqualUnderApprovedDiff || granted.Cases[0].Difference.Approval == "" {
		t.Fatal("correct approval refused", granted.Reasons)
	}
	if gate, err := granted.Conditions(c.Review); err != nil || gate.Mode != disposition.Tested || len(gate.Decisions) != 1 || !slices.Equal(gate.Differences, []string{"integer_division"}) {
		t.Fatal("missing receipt", err)
	}
	review := c.Review
	review.Decisions.Items = nil
	if _, err := granted.Conditions(review); err == nil {
		t.Fatal("report substituted for human decision")
	}
	if runProc(t, c, s, base, change("other")).Passed() {
		t.Fatal("broader change accepted")
	}
	multiple := func(int) Result {
		r := change("new")(0)
		r.Procedure.Sets[0].Ordered = sampleDigest("also", 2)
		return r
	}
	if r := runProc(t, c, s, base, multiple); r.Passed() || r.Cases[0].Difference != nil {
		t.Fatal("approved multiple unrelated observations")
	}
	missing := func(int) Result { r := change("new")(0); r.Procedure.Sets[1].Multiset.Count--; return r }
	if r := runProc(t, c, s, base, missing); r.Passed() || r.Cases[0].Difference != nil {
		t.Fatal("row loss hid in difference")
	}
	c.Private = true
	hidden := runProc(t, c, s, base, change("new"))
	o := hidden.Cases[0].Target[0]
	if hidden.Passed() || hidden.Cases[0].Difference != nil || o.Effects != nil || o.Isolation != Reset {
		t.Fatal("private data exposed")
	}
	c.Private = false
	c.Review.Basis.Catalog++
	if runProc(t, c, s, base, change("new")).Passed() {
		t.Fatal("other catalog")
	}
	c.Review.Basis.Catalog--
	c.Review.ManualRisks = []string{"transaction_control"}
	if r := runProc(t, c, s, base, change("new")); !r.Passed() || r.Verifiable() {
		t.Fatal("manual risk was not gated")
	}
}

func TestScalarApprovalDoesNotCoverCallContext(t *testing.T) {
	c := procedureContract()
	c.Procedure, c.Parameters, c.Tables, c.Returns = nil, nil, nil, contract().Returns
	c.Outline = outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: "CREATE FUNCTION dbo.p() RETURNS decimal(9,2) AS BEGIN RETURN 1 END"})
	s := parseProcedure(c, "format_version: 1\nobject: dbo.p\ncases:\n- name: a\n  call: {}\n  observe: {return: true, error: true}\n")
	run := func(right func(int) Result) CaseResult {
		r, err := c.Run(t.Context(), s, nil, &fake{ways: 1, call: returns("1")}, &fake{ways: 2, call: right})
		if err != nil || len(r.Cases) != 1 {
			t.Fatal(err, r.Reasons)
		}
		return r.Cases[0]
	}
	approveObserved(t, c, s, run(returns("2")).Difference)
	if got := run(returns("2")); got.Verdict != EqualUnderApprovedDiff {
		t.Fatal(got.Reason)
	}
	if got := run(func(i int) Result { return Result{Value: []string{"3", "2"}[i%2]} }); got.Reason != "target_depends_on_call_context" || got.Difference != nil {
		t.Fatal("approval covered inconsistent callers")
	}
}
