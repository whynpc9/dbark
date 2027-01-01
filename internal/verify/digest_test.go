package verify

import (
	"errors"
	"io"
	"path/filepath"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/value"
)

func TestIndependentCountAndUnorderedContent(t *testing.T) {
	limits := config.Limits{MemoryBudgetBytes: 1 << 20, TempDiskBudgetBytes: 4096}
	enc, err := value.New("table", "rules", []catalog.Column{{Name: "word", Type: "nvarchar", MaxBytes: 24, Nullable: true}})
	if err != nil {
		t.Fatal(err)
	}
	root, err := multiset.OpenSpool(filepath.Join(t.TempDir(), "spool"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	read := func(words ...any) multiset.Scan {
		return func(visit func([]any) error) error {
			for _, word := range words {
				if err := visit([]any{word}); err != nil {
					return err
				}
			}
			return nil
		}
	}
	run := func(count int64, words ...any) multiset.Summary {
		result, err := multiset.Measure(t.Context(), root, limits, 3, enc, count, read(words...))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	source := run(6, "É", "a", "A", nil, "", "a")
	target := run(6, "", "A", "a", "a", "É", nil)
	table := Table{CaptureMatched: true}
	table.compare(source, target)
	if len(table.Problems) != 0 || len(table.Differences) != 0 {
		t.Fatal("different input order affected comparison")
	}
	table = Table{CaptureMatched: true}
	table.compare(source, run(6, "É", "a", "A", nil, "", "A"))
	if !slices.Contains(table.Problems, "content_mismatch") || len(table.Differences) == 0 {
		t.Fatal("lost duplicate count")
	}
	table = Table{CaptureMatched: true}
	table.compare(source, run(7, "", "A", "a", "a", "É", nil))
	if !slices.Contains(table.Problems, "scan_count_mismatch") || !slices.Contains(table.Problems, "row_count_mismatch") {
		t.Fatal("COUNT was ignored")
	}
	partial, err := multiset.Measure(t.Context(), root, limits, 3, enc, 1, func(visit func([]any) error) error {
		if err := visit([]any{"one"}); err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) || partial.Digest != "" {
		t.Fatal("published an incomplete stream")
	}
	limits.SortMemoryBytes = 1
	if _, err := multiset.Measure(t.Context(), root, limits, 3, enc, 0, read()); !errors.Is(err, ErrBudget) {
		t.Fatal("missing sort reservation gate")
	}
	limits.SortMemoryBytes = 1 << 20
	limits.MemoryBudgetBytes = 1
	if _, err := multiset.Measure(t.Context(), root, limits, 3, enc, 0, read()); !errors.Is(err, ErrBudget) {
		t.Fatal("missing memory gate")
	}
}
