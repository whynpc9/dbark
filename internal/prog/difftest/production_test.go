package difftest

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
)

// The real MAC lives in the production session. This stand-in makes the
// content of the report and the scope of its result hash independently testable.
type guarded struct {
	*fake
	approval string
}

func (s guarded) ReadonlyApprovalHash() string { return s.approval }
func (s guarded) ObservationMAC(caseHash, side string, ordinal int, value string) string {
	h, _ := artifact.Hash([]any{caseHash, side, ordinal, value})
	return h
}

func TestProductionProvenanceAndProtectedValues(t *testing.T) {
	c := contract()
	c.Tables = nil
	c.Twin = "a registered twin must never appear here"
	s := suite(c, "- name: compare\n  call: {arguments: {a: 1}}\n  observe: {return: true, error: true}\n  covers: ["+branches(t, c)[1]+"]\n")
	approval := artifact.SHA256([]byte("decision"))
	run := func(call func(int) Result, decision string) Report {
		t.Helper()
		source := guarded{&fake{ways: 1, call: call}, decision}
		target := &fake{ways: 2, call: call}
		r, err := c.Run(t.Context(), s, nil, source, target)
		if err != nil || r.SourceSide != ProductionReadonly || !r.Withheld || r.ReadonlyApproval != decision || r.Twin != "" || r.Cases[0].Verdict != Equal {
			t.Fatal("wrong execution side", err)
		}
		d, err := c.Diagnose(t.Context(), s, SourceOnly, source)
		if err != nil || d.SourceSide != ProductionReadonly || !d.Withheld || d.ReadonlyApproval != decision || d.Twin != "" {
			t.Fatal("wrong diagnostic side", err)
		}
		data, err := json.Marshal([]any{r, d})
		for _, marker := range []string{"1234.56", "6543.21", "driver detail", c.Twin} {
			if err != nil || strings.Contains(string(data), marker) {
				t.Fatal("protected report disclosed a value, a message, or a twin")
			}
		}
		return r
	}
	for _, private := range []bool{false, true} {
		c.Private = private
		a := run(returns("1234.56"), approval)
		if !a.ValidHash() {
			t.Fatal("valid protected report refused")
		}
		if a.Cases[0].Source[0].ValueMAC == "" || a.Cases[0].Source[0].ValueMAC == a.Cases[0].Target[0].ValueMAC ||
			a.ResultHash == run(returns("6543.21"), approval).ResultHash ||
			a.ResultHash == run(returns("1234.56"), artifact.SHA256([]byte("new"))).ResultHash {
			t.Fatal("result is not bound to the decision and observations")
		}
		b := a
		b.SourceSide = SourceTwin
		if b.seal() != nil || a.ResultHash == b.ResultHash {
			t.Fatal("unbound side")
		}
		if b.ValidHash() {
			t.Fatal("inconsistent route was accepted after resealing")
		}
		a.Cases[0].Source[0].Message = "driver detail"
		if a.ValidHash() {
			t.Fatal("unexpected message accepted")
		}
		a.Cases[0].Source[0].Message = ""
		a.Cases[0].Source[0].ValueMAC = ""
		if a.seal() != nil || a.ValidHash() {
			t.Fatal("missing observation digest accepted")
		}
		run(fails(DivideZero, "driver detail"), approval)
	}
	f := &fake{ways: 1, call: returns("1234.56")}
	if _, err := c.Run(t.Context(), s, nil, guarded{f, ""}, f); err == nil {
		t.Fatal("empty authorization")
	}
	if _, err := c.Run(t.Context(), s, nil, f, guarded{f, approval}); err == nil {
		t.Fatal("production as target")
	}
	if _, err := c.Diagnose(t.Context(), s, TargetOnly, guarded{f, approval}); err == nil || f.calls != 0 {
		t.Fatal("production target diagnosis")
	}
}

type beginGuard struct {
	guarded
	begun bool
}

func (g *beginGuard) Begin(context.Context) error {
	g.begun = true
	return nil
}

func TestProtectedSourceRefusesAnyProcedureOrTableBeforeOpening(t *testing.T) {
	for _, procedure := range []bool{false, true} {
		c := contract()
		c.Tables = []Table{{StableID: "relation"}}
		if procedure {
			c.Tables = nil
			c.Procedure = &Procedure{}
		}
		s := Suite{Cases: []Case{{Name: "never", Omitted: make([]bool, len(c.Parameters))}}}
		src := &beginGuard{guarded: guarded{&fake{ways: 1}, artifact.SHA256([]byte("decision"))}}
		if _, err := c.Run(t.Context(), s, nil, src, &fake{}); err == nil || src.begun || src.calls != 0 {
			t.Fatal("production execution attempted")
		}
		if _, err := c.Diagnose(t.Context(), s, SourceOnly, src); err == nil || src.begun || src.calls != 0 {
			t.Fatal("production diagnosis attempted")
		}
	}
}
