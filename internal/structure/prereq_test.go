package structure_test

import (
	"reflect"
	"testing"

	"github.com/whynpc9/dbark/internal/structure"
)

func TestPrerequisiteIntegerExpressions(t *testing.T) {
	for _, k := range []string{structure.Check, structure.Default, structure.Generated} {
		src := `[a.b].[f"n](dbo.g(1),0)`
		if k == structure.Check {
			src += " > 0"
		}
		if _, reason := structure.Parse(k, src); reason == "" {
			t.Fatal("old grammar changed", k)
		}
		e, reason := structure.ParseCalls(k, src)
		if reason != "" || len(e.Calls()) != 2 || e.Calls()[0].Schema != "a.b" || e.Calls()[0].Name != `f"n` {
			t.Fatal("lost qualified call", k, reason)
		}
		sql, err := e.SQL()
		if err != nil {
			t.Fatal(err)
		}
		if replay, reason := structure.ParseCalls(k, sql); reason != "" || !reflect.DeepEqual(replay, e) {
			t.Fatal("qualified identifier did not round trip", k, reason)
		}
	}
	for _, x := range []string{"f(i)>1", "dbo.f(i)>1; DROP TABLE t", "db.dbo.f(i)>1", "dbo.f('hidden')>1", "dbo.f(i)>1 OR EXISTS(SELECT 1)"} {
		if _, reason := structure.ParseCalls(structure.Check, x); reason == "" {
			t.Fatal("unsafe predicate accepted")
		}
	}
	for _, opaque := range []string{"dbo.f(1.5)>0", "dbo.f(i)>0 AND i IN (1,2)"} {
		old, current := structure.Rule{Kind: structure.Check}, structure.Rule{Kind: structure.Check}
		old.Parse(opaque)
		current.ParseCalls(opaque)
		if current.Rejected == "" || !reflect.DeepEqual(old, current) {
			t.Fatal("opaque exclusion changed under v5")
		}
	}
	if _, reason := structure.ParseCalls(structure.Index, "dbo.f(i)>1"); reason == "" {
		t.Fatal("accepted function in filtered index")
	}
	for _, e := range []*structure.Expr{{Op: "call", Name: "f"}, {Op: "column", Name: "i", Schema: "x"}, {Op: "call", Name: "f", Schema: "x\x00"}} {
		if _, err := e.SQL(); err == nil {
			t.Fatal("malformed expression rendered")
		}
	}
}
