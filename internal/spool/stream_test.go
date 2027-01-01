package spool

import (
	"context"
	"errors"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
)

func checkRecords(t *testing.T, window int64, ids []byte) (int, error) {
	t.Helper()
	a := newAudit(t.Context(), window)
	for pass := 1; ; pass++ {
		if pass > len(ids) {
			t.Fatal("audit made no progress")
		}
		for _, id := range ids {
			nonce := [nonceBytes]byte{id}
			if err := a.add(nonce[:]); err != nil {
				return pass, err
			}
			if int64(len(a.seen)) > window {
				t.Fatal("audit exceeded the memory window")
			}
		}
		if !a.advance() {
			return pass, nil
		}
	}
}

func TestAuditWindows(t *testing.T) {
	ids := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8}
	for _, window := range []int64{1, 2, 3, 4, 9, 10} {
		passes, err := checkRecords(t, window, ids)
		if err != nil || int64(passes) != (int64(len(ids))+window-1)/window {
			t.Fatal("unique input", window, passes, err)
		}
		// Every pair of positions, within a window and across windows.
		for j := range ids {
			for i := range j {
				ids[j] = ids[i]
				_, err := checkRecords(t, window, ids)
				ids[j] = byte(j)
				if !errors.Is(err, artifact.ErrInvalid) {
					t.Fatal("missed a duplicate", window, i, j, err)
				}
			}
		}
	}
}

func TestAuditRecordLimit(t *testing.T) {
	a := newAudit(t.Context(), 1)
	a.skip, a.count = maxRecords-1, maxRecords-1
	var nonce [nonceBytes]byte
	if err := a.add(nonce[:]); err != nil {
		t.Fatal("last allowed record", err)
	}
	nonce[0]++
	if err := a.add(nonce[:]); !errors.Is(err, ErrLimit) {
		t.Fatal("ignored the per-key record limit", err)
	}
}

func TestCancelAuditDuringReplay(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := newAudit(ctx, 1)
	for id := range 2 {
		nonce := [nonceBytes]byte{byte(id)}
		if err := a.add(nonce[:]); err != nil {
			t.Fatal(err)
		}
	}
	if !a.advance() {
		t.Fatal("missing next window")
	}
	cancel()
	var nonce [nonceBytes]byte
	if err := a.add(nonce[:]); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation on replay", err)
	}
}
