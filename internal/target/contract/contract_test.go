package contract_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/contract"
)

// The simulated target has one unique pending key at a time. Only a commit
// publishes the private rows and receipt together.
type memory struct {
	mu      sync.Mutex
	pending *transaction
	rows    []contract.Row
	receipt target.Receipt
	fault   string
}

type transaction struct {
	store            *memory
	release, waiting chan struct{}
	receipt          target.Receipt
	rows             []contract.Row
}

func (m *memory) Begin(context.Context) (target.Tx[contract.Row], error) {
	return &transaction{store: m, release: make(chan struct{}), waiting: make(chan struct{})}, nil
}

func (m *memory) Read(_ context.Context, id string) (target.Receipt, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.receipt, m.receipt.ID == id, nil
}

func (m *memory) Rows(_ context.Context, id string) ([]contract.Row, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rows), nil
}

func (m *memory) WaitForClaim(ctx context.Context, old target.Tx[contract.Row]) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-old.(*transaction).waiting:
		return nil
	}
}

func (tx *transaction) Claim(ctx context.Context, k target.Key) error {
	m := tx.store
	m.mu.Lock()
	defer m.mu.Unlock()
	if old := m.pending; old != nil {
		close(old.waiting)
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			m.mu.Lock()
			return ctx.Err()
		case <-old.release:
			m.mu.Lock()
		}
	}
	if m.receipt.ID == k.ID || m.fault == "missing_conflict" {
		return target.ErrClaimConflict
	}
	m.pending = tx
	tx.receipt.Key = k
	return nil
}

func (tx *transaction) Append(_ context.Context, rows []contract.Row) (target.WriteStats, error) {
	var stats target.WriteStats
	for _, row := range rows {
		for _, r := range tx.rows {
			if r.Ordinal == row.Ordinal {
				return stats, errors.New("duplicate")
			}
		}
		tx.rows = append(tx.rows, row)
		stats.Affected++
	}
	switch tx.store.fault {
	case "warning":
		stats.Warning = true
	case "short":
		stats.Affected--
	}
	return stats, nil
}

func (tx *transaction) Complete(_ context.Context, r target.Receipt) error {
	if tx.store.fault == "seal" || tx.store.fault == "rollback" {
		return errors.New("seal failed")
	}
	tx.receipt = r
	return nil
}

func (tx *transaction) finish(publish bool) error {
	m := tx.store
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == tx {
		if publish {
			m.receipt, m.rows = tx.receipt, tx.rows
		}
		m.pending = nil
		close(tx.release)
	}
	return nil
}

func (tx *transaction) Commit() error {
	if tx.store.fault == "commit" {
		tx.finish(false)
		return errors.New("transaction lost")
	}
	return tx.finish(true)
}

func (tx *transaction) Rollback() error {
	tx.finish(false)
	if tx.store.fault == "rollback" {
		return errors.New("rollback not confirmed")
	}
	return nil
}

func TestSimulatedTarget(t *testing.T) {
	if err := contract.Atomic(t.Context(), new(memory), ""); err != nil {
		t.Fatal(err)
	}
	for _, commit := range []bool{true, false} {
		if err := contract.Serialization(t.Context(), new(memory), "", commit); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnconfirmedOrIncompleteWrites(t *testing.T) {
	for _, fault := range []string{"warning", "short", "seal", "rollback", "commit", "no_eof", "bad_count", "empty_digest", "missing_conflict", "incomplete_receipt"} {
		t.Run(fault, func(t *testing.T) {
			m := &memory{fault: fault}
			k := target.Key{ID: "x", Descriptor: "v1"}
			if fault == "incomplete_receipt" {
				m.receipt.Key = k
			}
			called := false
			got, err := target.WriteClaimed(t.Context(), m, k, func(w target.Writer[contract.Row]) (target.Draft, error) {
				called = true
				_ = w(contract.Row{Ordinal: 1})
				d := target.Draft{EOF: fault != "no_eof", Rows: 1, Digest: "digest"}
				if fault == "bad_count" {
					d.Rows++
				}
				if fault == "empty_digest" {
					d.Digest = ""
				}
				return d, nil
			})
			want := target.RolledBack
			switch fault {
			case "missing_conflict", "incomplete_receipt":
				if called || !errors.Is(err, target.ErrReceipt) {
					t.Fatal("replayed without a valid receipt")
				}
				want = target.Unknown
			case "rollback", "commit":
				want = target.Unknown
			}
			if err == nil || got.State != want || len(m.rows) != 0 || m.pending != nil || m.receipt.EOF {
				t.Fatalf("state=%v, err=%v", got.State, err)
			}
		})
	}
}

func TestPanicRollsBackAndRevokesWriter(t *testing.T) {
	m := new(memory)
	var w target.Writer[contract.Row]
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		_, _ = target.WriteClaimed(t.Context(), m, target.Key{ID: "x", Descriptor: "v1"}, func(write target.Writer[contract.Row]) (target.Draft, error) {
			w = write
			panic("load failed")
		})
	}()
	if m.pending != nil || !errors.Is(w(contract.Row{}), target.ErrClosed) {
		t.Fatal("transaction or writer escaped")
	}
}

func TestCanceledClaimCannotDecideOldOutcome(t *testing.T) {
	m := new(memory)
	k := target.Key{ID: "inflight", Descriptor: "v1"}
	old, err := m.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = old.Claim(t.Context(), k); err != nil {
		t.Fatal(err)
	}
	defer old.Rollback()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		called := false
		r, e := target.WriteClaimed(ctx, m, k, func(target.Writer[contract.Row]) (target.Draft, error) {
			called = true
			return target.Draft{}, nil
		})
		if called || !errors.Is(e, context.Canceled) || r.State != target.Unknown {
			e = errors.New("canceled waiter guessed the old outcome or ran load")
		} else {
			e = nil
		}
		done <- e
	}()
	wait, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	if err = m.WaitForClaim(wait, old); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if m.pending != old {
		t.Fatal("competing rollback touched the owner")
	}
}

func TestReconcileSerializesWithoutWriting(t *testing.T) {
	for _, committed := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		m := new(memory)
		key := target.Key{ID: "inflight", Descriptor: "bound"}
		owner, err := m.Begin(ctx)
		if err != nil || owner.Claim(ctx, key) != nil {
			t.Fatal("failed to set up a pending claim")
		}
		if err := owner.Complete(ctx, target.Receipt{Key: key, Draft: target.Draft{EOF: true, Digest: "sealed"}}); err != nil {
			t.Fatal(err)
		}
		type answer struct {
			result target.Result
			err    error
		}
		done := make(chan answer, 1)
		go func() {
			r, err := target.Reconcile(ctx, m, key)
			done <- answer{r, err}
		}()
		if err := m.WaitForClaim(ctx, owner); err != nil {
			t.Fatal(err)
		}
		want := target.RolledBack
		if committed {
			want = target.AlreadyDone
			err = owner.Commit()
		} else {
			err = owner.Rollback()
		}
		got := <-done
		if err != nil || got.err != nil || got.result.State != want || m.pending != nil || len(m.rows) != 0 ||
			(m.receipt.ID == key.ID) != committed {
			t.Fatalf("reconcile changed the owner's outcome or retained a claim: %+v", got)
		}
	}
}

func TestReconcileCannotAcceptMissingOrCorruptEvidence(t *testing.T) {
	key := target.Key{ID: "k", Descriptor: "sealed"}
	for _, m := range []*memory{
		{fault: "missing_conflict"},
		{receipt: target.Receipt{Key: key}},
		{receipt: target.Receipt{Key: target.Key{ID: "k", Descriptor: "other"}, Draft: target.Draft{EOF: true, Digest: "changed"}}},
	} {
		if r, err := target.Reconcile(t.Context(), m, key); !errors.Is(err, target.ErrReceipt) || r.State != target.Unknown {
			t.Fatal("accepted invalid evidence")
		}
	}
	m := &memory{fault: "rollback"}
	if r, err := target.Reconcile(t.Context(), m, key); err == nil || r.State != target.Unknown {
		t.Fatal("assumed rollback on an unconfirmed outcome")
	}
}
