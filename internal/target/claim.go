// Package target implements claim-before-write for a target transaction.
// The caller must already own the namespace and bind the descriptor to the
// immutable run, capture, table generation, physical identity and chunk.
package target

import (
	"context"
	"errors"
	"sync"
)

type State string

const (
	NotStarted  State = "not_started"
	Committed   State = "committed"
	AlreadyDone State = "already_done"
	RolledBack  State = "rolled_back"
	Unknown     State = "unknown"
)

var (
	ErrClaimConflict = errors.New("chunk key already claimed")
	ErrReceipt       = errors.New("missing, incomplete or conflicting receipt")
	ErrClosed        = errors.New("writer used outside load callback")
	ErrIncomplete    = errors.New("unhandled warning, short write or incomplete stream")
)

type Key struct{ ID, Descriptor string }

type Draft struct {
	Rows   int64
	Digest string
	EOF    bool
}

type Receipt struct {
	Key
	Draft
}

type Result struct {
	State   State
	Receipt Receipt
}

type WriteStats struct {
	Affected int64
	Warning  bool
}

// Store.Read must use a fresh committed read on the verified primary route.
// Begin pins a physical connection. Commit and Rollback retire it even on error.
type Store[T any] interface {
	Read(context.Context, string) (Receipt, bool, error)
	Begin(context.Context) (Tx[T], error)
}

type Tx[T any] interface {
	Claim(context.Context, Key) error
	Append(context.Context, []T) (WriteStats, error)
	Complete(context.Context, Receipt) error
	Commit() error
	Rollback() error
}

// Writer consumes a batch synchronously. The callback has no transaction handle.
type Writer[T any] func(...T) error

func verified(key Key, receipt Receipt) bool {
	return receipt.Key == key && receipt.EOF && receipt.Digest != "" && receipt.Rows >= 0
}

// WriteClaimed is also the reconciliation path after Unknown. Absence of a
// receipt alone never authorizes load. A competing transaction may still own
// the key and only the unique claim can serialize against its final outcome.
func WriteClaimed[T any](ctx context.Context, store Store[T], key Key, load func(Writer[T]) (Draft, error)) (Result, error) {
	if load == nil {
		return Result{State: Unknown}, ErrIncomplete
	}
	return claimed(ctx, store, key, load)
}

// Reconcile proves a previous writer's outcome without writing data. A
// successful temporary claim is rolled back. It never authorizes a later
// write to bypass the normal fresh read and unique claim.
func Reconcile[T any](ctx context.Context, store Store[T], key Key) (Result, error) {
	return claimed(ctx, store, key, nil)
}

func claimed[T any](ctx context.Context, store Store[T], key Key, load func(Writer[T]) (Draft, error)) (Result, error) {
	unknown := Result{State: Unknown}
	before := unknown
	if load != nil {
		// A failed read or Begin cannot have written this attempt's data.
		// A reconciliation probe still has an earlier unknown to resolve.
		before.State = NotStarted
	}
	if err := ctx.Err(); err != nil {
		return before, err
	}
	if key.ID == "" || key.Descriptor == "" {
		return before, ErrIncomplete
	}
	read := func() (Result, bool, error) {
		r, found, err := store.Read(ctx, key.ID)
		if err != nil || !found {
			return unknown, false, err
		}
		if !verified(key, r) {
			return unknown, true, ErrReceipt
		}
		return Result{State: AlreadyDone, Receipt: r}, true, nil
	}
	if result, found, err := read(); err != nil || found {
		if !found {
			return before, err
		}
		return result, err
	}
	tx, err := store.Begin(ctx)
	if err != nil {
		return before, err
	}
	finished := false
	defer func() {
		// A panic during load must not leave an open claim.
		if !finished {
			_ = tx.Rollback()
		}
	}()
	if err = tx.Claim(ctx, key); err != nil {
		finished = true
		if rb := tx.Rollback(); rb != nil {
			return unknown, errors.Join(err, rb)
		}
		if !errors.Is(err, ErrClaimConflict) {
			// Rolling back our waiter proves nothing about an older
			// owner. Keep a cancelled wait unresolved.
			if ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				return before, err
			}
			return unknown, err
		}
		result, found, err := read()
		if err == nil && !found {
			err = ErrReceipt
		}
		return result, err
	}
	if load == nil {
		finished = true
		if err := tx.Rollback(); err != nil {
			return unknown, err
		}
		return Result{State: RolledBack}, nil
	}
	draft, err := withWriter(ctx, tx, load)
	r := Receipt{key, draft}
	if err == nil {
		err = tx.Complete(ctx, r)
	}
	if err == nil {
		err = ctx.Err()
	}
	finished = true
	if err != nil {
		if rb := tx.Rollback(); rb != nil {
			return unknown, errors.Join(err, rb)
		}
		return Result{State: RolledBack}, err
	}
	if err = tx.Commit(); err != nil {
		// Even a broken socket can mean that COMMIT reached the server.
		return unknown, err
	}
	return Result{State: Committed, Receipt: r}, nil
}

func withWriter[T any](ctx context.Context, tx Tx[T], load func(Writer[T]) (Draft, error)) (draft Draft, err error) {
	var mu sync.Mutex
	var failed error
	var written int64
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		tx = nil
		err = errors.Join(err, failed, ctx.Err())
		if err == nil && (!draft.EOF || draft.Digest == "" || draft.Rows != written) {
			err = ErrIncomplete
		}
	}()
	return load(func(rows ...T) error {
		mu.Lock()
		defer mu.Unlock()
		if tx == nil {
			return ErrClosed
		}
		if failed != nil {
			return failed
		}
		if failed = ctx.Err(); failed != nil {
			return failed
		}
		if len(rows) == 0 {
			return nil
		}
		stats, e := tx.Append(ctx, rows)
		switch {
		case e != nil:
			failed = e
		case stats.Warning || stats.Affected != int64(len(rows)):
			failed = ErrIncomplete
		default:
			written += stats.Affected
		}
		return failed
	})
}
