package capture

import (
	"math"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
)

func TestContinuation(t *testing.T) {
	v := func(n int64) *int64 { return &n }
	seq := plan.Counter{Kind: "sequence", Minimum: math.MinInt64, Maximum: math.MaxInt64, Start: 7, Increment: 1}
	id := seq
	id.Kind = "identity"
	id.Minimum++
	id.Maximum--
	used := func(n int64) Position { return Position{Current: v(n), LastUsed: v(n), Called: true} }
	for _, tc := range []struct {
		name string
		c    plan.Counter
		p    Position
		high *int64
		want int64
		ok   bool
	}{
		{"first", seq, Position{Current: v(7)}, nil, 7, true},
		{"called once", seq, used(7), nil, 8, true},
		{"deleted rows", seq, used(400), nil, 401, true},
		{"range", seq, Position{Current: v(201), LastUsed: v(20), Called: true}, v(8), 202, true},
		{"reserved only", seq, Position{Current: v(12)}, nil, 13, true},
		{"manual value", seq, used(11), v(91), 92, true},
		{"not generated", id, Position{Current: v(7)}, nil, 7, true},
		{"unused reseed", id, Position{Current: v(9007199254740993)}, nil, 9007199254740993, true},
		{"truncated and reseeded below original seed", id, Position{Current: v(-3)}, nil, -3, true},
		{"deleted and reseeded", id, used(99), nil, 100, true},
		{"negative history", id, used(-5), v(-4), -3, true},
		{"unused identity at limit", id, Position{Current: v(id.Maximum)}, nil, id.Maximum, true},
		{"unused identity above limit", id, Position{Current: v(math.MaxInt64)}, nil, 0, false},
		{"unused identity below limit", id, Position{Current: v(math.MinInt64)}, nil, 0, false},
		{"missing identity position", id, Position{}, nil, 0, false},
		{"mismatched identity state", id, Position{Current: v(6), LastUsed: v(5), Called: true}, nil, 0, false},
		{"bound higher than reseed", id, used(3), v(101), 102, true},
		{"near limit", seq, used(math.MaxInt64 - 1), nil, math.MaxInt64, true},
		{"limit", seq, used(math.MaxInt64), nil, 0, false},
		{"bound at limit", seq, used(9), v(math.MaxInt64), 0, false},
		{"identity limit", id, used(math.MaxInt64 - 1), nil, 0, false},
		{"exhausted", seq, Position{Current: v(7), Exhausted: true}, nil, 0, false},
		{"missing sequence position", seq, Position{}, nil, 0, false},
		{"invalid call flag", seq, Position{Current: v(7), Called: true}, nil, 0, false},
		{"inconsistent history", seq, Position{Current: v(12), LastUsed: v(15), Called: true}, nil, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := continuation(tc.c, tc.p, tc.high)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("want (%d,%t) got (%d,%t)", tc.want, tc.ok, got, ok)
			}
		})
	}
	for _, step := range []int64{0, -1, 2, math.MaxInt64} {
		seq.Increment = step
		if _, ok := continuation(seq, used(7), nil); ok {
			t.Fatal("unsupported increment")
		}
	}
}

func TestGeneratorAttestationAndSeal(t *testing.T) {
	o := plan.Entry{Object: catalog.Object{StableID: "seq", Kind: "sequence"}, Decision: plan.Auto, Counter: &plan.Counter{Kind: "sequence", Start: 2, Minimum: 1, Maximum: 8, Increment: 1}}
	p := plan.Plan{Contract: plan.Contract{Objects: []plan.Entry{o}, FormatVersion: plan.FormatVersion, Executable: true,
		Rules: plan.Rules, Chunking: plan.Chunking{Strategy: "integer_key_ranges", TargetRows: 5}}}
	f := Freeze{GeneratorsFrozen: true, SequenceUsage: map[string]string{"seq": "catalog_defaults_only"}}
	if f.coversGenerators(p.Generators()) {
		t.Fatal("unbound sequence treated as a known default")
	}
	f.SequenceUsage["seq"] = "direct_calls_no_other_bindings"
	n := int64(2)
	m := Manifest{FormatVersion: FormatVersion, Encoding: Encoding, Tables: []Table{},
		Epoch: Epoch{Evidence: f, Positions: []Position{{ID: "seq", Current: &n}}}, Generators: []Continuation{{ID: "seq", Next: 2}}}
	if err := m.Validate(p); err != nil {
		t.Fatal(err)
	}
	missing := m
	missing.Tables = nil
	if missing.Validate(p) == nil {
		t.Fatal("accepted a missing table list")
	}
	empty := p
	empty.Objects = nil
	if (Manifest{FormatVersion: FormatVersion, Encoding: Encoding, Tables: []Table{}}).Validate(empty) == nil {
		t.Fatal("accepted neither tables nor generators")
	}
	m.Generators[0].Next++
	if m.validateGenerators(p) == nil {
		t.Fatal("accepted a different continuation")
	}
	m.Generators[0].Next--
	m.Epoch.Evidence.GeneratorsFrozen = false
	if m.validateGenerators(p) == nil {
		t.Fatal("accepted an unverified source freeze")
	}
}

func TestPostgresContinuation(t *testing.T) {
	ptr := func(n int64) *int64 { return &n }
	c := plan.Counter{Kind: "sequence", Rule: plan.PostgresContinuation, Start: 5, Increment: 3, Minimum: math.MinInt64, Maximum: math.MaxInt64, Cached: true, CacheSize: 4}
	for _, tc := range []struct {
		last   int64
		called bool
		high   *int64
		want   int64
		ok     bool
	}{
		{5, false, nil, 5, true}, {-100, false, nil, -100, true}, {14, true, nil, 17, true},
		{14, true, ptr(900), 902, true}, {5, false, ptr(5), 8, true},
		{math.MinInt64, false, ptr(math.MaxInt64 - 1), math.MaxInt64, true},
		{math.MaxInt64 - 1, true, nil, 0, false}, {5, false, ptr(math.MaxInt64), 0, false},
	} {
		if got, ok := continuation(c, Position{Current: &tc.last, Called: tc.called}, tc.high); got != tc.want || ok != tc.ok {
			t.Fatalf("continuation %+v = %d, %t", tc, got, ok)
		}
	}
	c.Bindings = []plan.CounterBinding{{Type: "bigint"}, {Type: "smallint"}}
	if _, ok := continuation(c, Position{Current: ptr(5)}, ptr(32767)); ok {
		t.Fatal("shared narrow consumer overflow")
	}
}
