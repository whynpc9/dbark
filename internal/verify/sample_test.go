package verify

import (
	"context"
	"encoding/hex"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/value"
)

func scanRows(rows [][]any) multiset.Scan {
	return func(visit func([]any) error) error {
		for _, row := range rows {
			if err := visit(row); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestSampleRetainsExactCoverageAndComparesOnlySelectedBuckets(t *testing.T) {
	enc, err := value.New("sample", "test", []catalog.Column{{Name: "n", Type: "int"}})
	if err != nil {
		t.Fatal(err)
	}
	root, err := multiset.OpenSpool(t.TempDir() + "/scratch")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx := context.Background()
	l := config.Limits{MemoryBudgetBytes: 1 << 20, TempDiskBudgetBytes: 1 << 20}
	const bits = 8
	var rows [][]any
	for i := range 300 {
		rows = append(rows, []any{int64(i)})
	}
	full, err := multiset.Measure(ctx, root, l, bits, enc, 300, scanRows(rows))
	if err != nil {
		t.Fatal(err)
	}
	original := full.Digest
	s := selectSample(full)
	evidence, included := s.project(full)
	if included == 0 || included >= 300 || evidence.Scanned != 300 || evidence.ExactCount != 300 || evidence.Digest == original {
		t.Fatal("sample did not preserve independent count and actual coverage")
	}
	if data, err := hex.DecodeString(evidence.Digest); err != nil || len(data) != 32 {
		t.Fatal("bad sample digest")
	}
	// A rehearsal can miss unselected changes. Count and scan completeness
	// still cover the whole input, even with a tiny sort disk allowance.
	l.TempDiskBudgetBytes = int64(32*included + 28)
	check := func(rows [][]any, count int64) multiset.Summary {
		got, err := measureTarget(ctx, root, l, bits, enc, count, scanRows(rows), &s)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	slices.Reverse(rows)
	if got := check(rows, 300); got.Evidence != evidence.Evidence || !slices.Equal(got.Buckets, evidence.Buckets) {
		t.Fatal("sample depends on order")
	}
	var outside, inside [][]any
	for _, r := range rows {
		h, _ := enc.RowHash(r)
		if s.includes(multiset.BucketID(h, bits)) {
			inside = append(inside, r)
		} else {
			outside = append(outside, r)
		}
	}
	outside[0] = outside[1]
	if got := check(slices.Concat(inside, outside), 300); got.Evidence != evidence.Evidence {
		t.Fatal("included non-sampled change")
	}
	inside[0] = outside[0]
	if got := check(slices.Concat(inside, outside), 300); got.Digest == evidence.Digest {
		t.Fatal("ignored sampled change")
	}
	table := Table{CaptureMatched: true}
	table.compare(evidence, check(rows[:299], 300))
	if !slices.Contains(table.Problems, "scan_count_mismatch") {
		t.Fatal("short read hidden by sampling")
	}
}
