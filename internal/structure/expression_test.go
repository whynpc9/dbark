package structure_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/structure"
)

func TestNormalizeAndRender(t *testing.T) {
	for _, tc := range []struct{ kind, source, live string }{
		{structure.Check, "([qty]<>(0) AND [net] IS NOT NULL)", ` ( "qty" != 0 AND NOT ("net" IS NULL ) ) `},
		{structure.Check, `([qty]>0 OR [qty] IS NULL)`, `"qty">0 OR "qty" IS NULL`},
		{structure.Check, `NOT ([price]>0 AND ([qty] IS NULL OR [qty]>=0))`, `"price"<=0 OR ("qty" IS NOT NULL AND "qty"<0)`},
		{structure.Generated, `(([p]]x]+[qty]) * (2))`, `("p]x"+"qty")*2`},
		{structure.Default, "(( -25 ))", "(-25)"},
	} {
		a, b := structure.Rule{Kind: tc.kind}, structure.Rule{Kind: tc.kind}
		a.Parse(tc.source)
		b.Parse(tc.live)
		if a.Rejected != "" || b.Rejected != "" || a.Fingerprint() != b.Fingerprint() {
			t.Fatalf("normalization %s %s %s", tc.source, a.Rejected, b.Rejected)
		}
		text, err := a.Expression.SQL()
		if err != nil {
			t.Fatal(err)
		}
		b.Parse(text)
		if a.Fingerprint() != b.Fingerprint() {
			t.Fatal("rendered different tree", text)
		}
	}
	e, reason := structure.Parse(structure.Generated, `[qty]+[qty2]`)
	if reason != "" {
		t.Fatal(reason)
	}
	bound, ok := e.Bind(func(col string) (string, bool) { return col + `";--`, true })
	sql, err := bound.SQL()
	if !ok || err != nil || sql != `("qty"";--" + "qty2"";--")` {
		t.Fatal("identifier escaping", sql)
	}
	if _, ok := e.Bind(func(col string) (string, bool) { return col, col == "qty" }); ok {
		t.Fatal("unresolved name accepted")
	}
}

func TestOpaqueDefinitions(t *testing.T) {
	for _, def := range []string{`(N'NEVER_COPY')`, `dbo.plus(4)`, `(1); DROP TABLE x`, `NEXT VALUE FOR x`, `1 / 3`, `GETDATE()`} {
		d := structure.Rule{Kind: structure.Default}
		d.Parse(def)
		b, _ := json.Marshal(d)
		if d.Rejected == "" || d.Expression != nil || len(d.RejectedHash) != 64 || strings.Contains(string(b), "NEVER_COPY") {
			t.Fatal("unsafe definition", def)
		}
	}
	a, b := structure.Rule{Kind: structure.Check}, structure.Rule{Kind: structure.Check}
	a.Parse("dbo.f([x]) = 'a b'")
	b.Parse("dbo.f ( [x] ) /* note */ ='a b'")
	if a.Fingerprint() != b.Fingerprint() {
		t.Fatal("formatting affected opaque definition")
	}
	b.Parse("dbo.f([x]) = 'ab'")
	if a.Fingerprint() == b.Fingerprint() {
		t.Fatal("literal lost")
	}
	for _, bad := range []*structure.Expr{nil, {Op: "DROP"}, {Op: "+"}, {Op: "column", Name: "\x00"}, {Op: "integer", Args: []*structure.Expr{{Op: "integer"}}}} {
		if _, err := bad.SQL(); err == nil {
			t.Fatal("rendered invalid tree")
		}
	}
}

func TestSemanticKeys(t *testing.T) {
	d := structure.Rule{Kind: structure.Index, Keys: []structure.Key{{Name: "a"}, {Name: "b", Descending: true}},
		Include: []string{"z", "x"}, Unique: true, Nulls: structure.NotDistinct}
	want := d.Fingerprint()
	slices.Reverse(d.Include)
	if d.Fingerprint() != want {
		t.Fatal("included column delivery order is not significant")
	}
	for _, change := range []func(*structure.Rule){
		func(v *structure.Rule) { v.Disabled = true }, func(v *structure.Rule) { v.Untrusted = true },
		func(v *structure.Rule) { v.Nulls = structure.AllNullDistinct }, func(v *structure.Rule) { v.Unique = false },
		func(v *structure.Rule) { v.Keys[1].Descending = false }, func(v *structure.Rule) { slices.Reverse(v.Keys) },
	} {
		copy := d
		copy.Keys = slices.Clone(d.Keys)
		change(&copy)
		if copy.Fingerprint() == want {
			t.Fatal("lost key semantics")
		}
	}
}
