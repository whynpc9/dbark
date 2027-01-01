package verify

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/value"
)

func TestOrderedDiagnosisChecksBothTailsAndEOF(t *testing.T) {
	rows := func(keys ...int64) multiset.Scan {
		var input [][]any
		for _, k := range keys {
			input = append(input, []any{k})
		}
		return scanRows(input)
	}
	var pairs [][2]int64
	add := func(a, b []any) error {
		p := [2]int64{}
		if a != nil {
			p[0] = a[0].(int64)
		}
		if b != nil {
			p[1] = b[0].(int64)
		}
		pairs = append(pairs, p)
		return nil
	}
	if err := mergeByKey(0, rows(-3, 2, 4), rows(-5, -3, 1, 4, 7), add); err != nil || !slices.Equal(pairs, [][2]int64{{0, -5}, {-3, -3}, {0, 1}, {2, 0}, {4, 4}, {0, 7}}) {
		t.Fatal("failed to cover both ranges", pairs, err)
	}
	broken := func(visit func([]any) error) error {
		if err := visit([]any{int64(1)}); err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	}
	for _, x := range []multiset.Scan{rows(1, 1), rows(2, 1), broken} {
		if mergeByKey(0, x, rows(1), add) == nil || mergeByKey(0, rows(1), x, add) == nil {
			t.Fatal("accepted broken or unordered stream")
		}
	}
	if err := mergeByKey(0, broken, rows(), add); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("lost read error", err)
	}
}

func diagnosticTable(t *testing.T, authorized bool) *refinement {
	t.Helper()
	columns := []catalog.Column{{Name: "k", Ordinal: 1, Type: "int"}, {Name: "c", Ordinal: 3, Type: "nvarchar", MaxBytes: 64, Nullable: true}, {Name: "d", Ordinal: 5, Type: "decimal", Precision: 10, Scale: 2}}
	enc, err := value.New("table", "mapping", columns)
	if err != nil {
		t.Fatal(err)
	}
	o := plan.Entry{Object: catalog.Object{StableID: "table", Structure: catalog.Structure{Columns: columns, PrimaryKey: []string{"k"}}}}
	table := Table{ID: "table"}
	for i := range 8 {
		table.Differences = append(table.Differences, Difference{ID: &i})
	}
	return &refinement{diagnostics: diagnostics{key: bytes.Repeat([]byte{1}, 32), authorized: authorized}, o: o, enc: enc, t: table, bits: 3}
}

func TestChangedColumnsUseCanonicalValuesAndProtectedKeys(t *testing.T) {
	a, b := []any{int64(123456), nil, "1.20"}, []any{int64(123456), "", "1.2"}
	var first string
	for _, auth := range []bool{false, true} {
		r := diagnosticTable(t, auth)
		if err := r.keyed(0, a, b); err != nil {
			t.Fatal(err)
		}
		if r.groups != 1 || (len(r.values) == 1) != auth {
			t.Fatal("unexpected disclosure")
		}
		for _, bucket := range r.t.Differences {
			for _, row := range bucket.Rows {
				if row.Kind != "changed" || !slices.Equal(row.Columns, []int{3}) || len(row.Fingerprint) != 64 || first != "" && first != row.Fingerprint {
					t.Fatal("incorrect column equality, ordinals or fingerprint")
				}
				first = row.Fingerprint
			}
		}
	}
	if first == "" {
		t.Fatal("no diagnosis")
	}
	other := diagnosticTable(t, false)
	other.key[0]++
	if err := other.keyed(0, a, b); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range other.t.Differences {
		for _, row := range bucket.Rows {
			if row.Fingerprint == first {
				t.Fatal("key linkable across runs")
			}
		}
	}
}

func TestUnorderedDiagnosisWindowsDoNotLoseDuplicates(t *testing.T) {
	r := diagnosticTable(t, true)
	// A changed group beyond the first full window, in opposite orders.
	// The target group is repeated before and after every eviction.
	const n = 9300
	row := func(k int) []any { return []any{int64(k), "z", "1.20"} }
	passes := 0
	err := r.unordered(func(left, right func([]any) error) error {
		passes++
		if passes > 3 {
			t.Fatal("window did not advance")
		}
		for k := n; k >= 0; k-- {
			if err := left(row(k)); err != nil {
				return err
			}
		}
		if err := right(row(n)); err != nil {
			return err
		}
		for k := range n + 1 {
			if err := right(row(k)); err != nil {
				return err
			}
		}
		return right(row(n))
	})
	if err != nil || passes != 2 || r.groups != 1 || r.t.Truncated || len(r.values) != 1 || !bytes.Equal(r.values[0].Source, r.values[0].Target) {
		t.Fatal("incorrect window result", err, passes, r.groups)
	}
	for _, b := range r.t.Differences {
		for _, g := range b.Rows {
			if g.Kind != "multiplicity" || g.SourceRows != 1 || g.TargetRows != 3 || len(g.Columns) != 0 {
				t.Fatal("lost count across window boundary")
			}
		}
	}
}

func TestDiagnosticLimitsAndPartialHeapReads(t *testing.T) {
	r := diagnosticTable(t, false)
	add := func(n int) []any { return []any{int64(n), "a", "1.2"} }
	if err := r.unordered(func(left, right func([]any) error) error {
		if err := left(add(1)); err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	}); !errors.Is(err, io.ErrUnexpectedEOF) || r.groups != 0 {
		t.Fatal("reported incomplete group")
	}
	if err := r.unordered(func(left, right func([]any) error) error {
		for i := range maxGroups + 1 {
			if err := left(add(i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil || r.groups != maxGroups || !r.t.Truncated || len(r.values) != 0 {
		t.Fatal("diagnostic cap not enforced", err)
	}
	r = diagnosticTable(t, true)
	r.valueBytes = maxValueBytes
	if err := r.keyed(0, add(0), nil); err != nil || r.groups != 1 || len(r.values) != 0 || !r.t.Truncated {
		t.Fatal("authorized values exceeded cap")
	}
}
