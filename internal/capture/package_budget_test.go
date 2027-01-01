package capture

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/spool"
)

func TestPackageMetadataLimits(t *testing.T) {
	for _, tc := range []struct{ process, document, inventory int64 }{
		{128, 32, 16},
		{512, 64, 64},
		{2048, 64, 128},
	} {
		l := config.Limits{MemoryBudgetBytes: tc.process << 20, TempDiskBudgetBytes: 50 << 30}
		got := spoolLimits(l)
		if got.MaxJSONBytes != tc.document<<20 || got.InventoryBytes != tc.inventory<<20 || got.TempDiskBudgetBytes != l.TempDiskBudgetBytes {
			t.Errorf("process budget %d MiB produced %+v", tc.process, got)
		}
	}
}

// Exercise the same limits as Export and OpenPackage. Scale the process
// budget down so we can cross the exact JSON boundary on every test run.
func TestPackageMetadataRoundTrip(t *testing.T) {
	const env = "DBARK_TEST_METADATA_KEY"
	t.Setenv(env, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	dir := filepath.Join(t.TempDir(), "package")
	l := config.Limits{MemoryBudgetBytes: 1 << 20, TempDiskBudgetBytes: 2 << 20}
	s, err := spool.Open(dir, env, true, spoolLimits(l))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// JSON adds two quotes. The inventory reservation must not impose
	// a second division on the original quarter-of-memory limit.
	payload := strings.Repeat("x", int(l.MemoryBudgetBytes/4)-2)
	if _, err := s.WriteJSON(spool.Start, payload+"x"); !errors.Is(err, spool.ErrLimit) {
		t.Fatal("accepted an oversized start", err)
	}
	var refs []spool.Ref
	for _, name := range []string{spool.Start, tableName(strings.Repeat("a", 64))} {
		ref, err := s.WriteJSON(name, payload)
		if err != nil {
			t.Fatal(name, err)
		}
		refs = append(refs, ref)
	}
	if _, err := s.Seal(t.Context(), refs, payload+"x", nil); !errors.Is(err, spool.ErrLimit) {
		t.Fatal("accepted an oversized seal", err)
	}
	seal, err := s.Seal(t.Context(), refs, payload, nil)
	if err != nil {
		t.Fatal(err)
	}
	refs = append(refs, seal)
	for _, change := range []int64{-1, 0} {
		limits := l
		limits.MemoryBudgetBytes += change
		r, err := spool.Open(dir, env, false, spoolLimits(limits))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if err := r.Check(t.Context(), refs); err != nil {
			t.Fatal(err)
		}
		for _, ref := range refs {
			var got string
			actual, err := r.ReadJSON(ref.Name, &got)
			if change < 0 {
				if !errors.Is(err, spool.ErrLimit) {
					t.Fatal("accepted oversized metadata", ref.Name, err)
				}
			} else if err != nil || actual != ref || got != payload {
				t.Fatal("metadata round trip", ref.Name, err)
			}
		}
	}
}
