// Package contract runs identical P0 checks against real and simulated targets.
// All keys and values are synthetic and belong to the caller's isolated fixture.
package contract

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/whynpc9/dbark/internal/target"
)

type Row struct {
	Ordinal int
	Text    string
}

// Rows returns committed rows in ordinal order on an independent connection.
// WaitForClaim must observe the second transaction waiting on the first.
type Fixture interface {
	target.Store[Row]
	Rows(context.Context, string) ([]Row, error)
	WaitForClaim(context.Context, target.Tx[Row]) error
}

var sample = []Row{{1, "a"}, {2, "中🧪 "}, {3, "a"}}

func draft() target.Draft {
	h := sha256.New()
	for _, row := range sample {
		fmt.Fprintf(h, "%d:%d:%s", row.Ordinal, len(row.Text), row.Text)
	}
	return target.Draft{Rows: int64(len(sample)), Digest: fmt.Sprintf("%x", h.Sum(nil)), EOF: true}
}

func check(ctx context.Context, f Fixture, key target.Key, complete bool) error {
	r, found, err := f.Read(ctx, key.ID)
	if err != nil {
		return err
	}
	if found != complete || (found && (r.Key != key || r.Draft != draft())) {
		return target.ErrReceipt
	}
	rows, err := f.Rows(ctx, key.ID)
	if err != nil {
		return err
	}
	if (!complete && len(rows) != 0) || (complete && !slices.Equal(rows, sample)) {
		return errors.New("committed rows do not match receipt")
	}
	return nil
}

// Atomic verifies isolation, rollback on callback failure, sticky append
// errors, writer lifetime, descriptor checks and the no-replay path.
func Atomic(ctx context.Context, f Fixture, prefix string) error {
	key := target.Key{ID: prefix + "atomic", Descriptor: "v1"}
	abort := errors.New("deliberate rollback")
	var escaped target.Writer[Row]
	result, err := target.WriteClaimed(ctx, f, key, func(write target.Writer[Row]) (target.Draft, error) {
		escaped = write
		if err := write(sample...); err != nil {
			return target.Draft{}, err
		}
		if err := check(ctx, f, key, false); err != nil {
			return target.Draft{}, err
		}
		return draft(), abort
	})
	if !errors.Is(err, abort) || result.State != target.RolledBack || !errors.Is(escaped(sample...), target.ErrClosed) {
		return fmt.Errorf("unconfirmed rollback or escaped writer: %v", err)
	}
	if err = check(ctx, f, key, false); err != nil {
		return err
	}
	var rejected bool
	result, err = target.WriteClaimed(ctx, f, key, func(write target.Writer[Row]) (target.Draft, error) {
		// The duplicate must stop this batch. Even ignoring the error and
		// returning a plausible row count cannot produce a receipt.
		rejected = write(sample[0], sample[0], sample[2]) != nil
		return draft(), nil
	})
	if !rejected || err == nil || result.State != target.RolledBack {
		return errors.New("failed batch accepted")
	}
	if err = check(ctx, f, key, false); err != nil {
		return err
	}
	result, err = target.WriteClaimed(ctx, f, key, func(write target.Writer[Row]) (target.Draft, error) {
		escaped = write
		return draft(), write(sample...)
	})
	if err != nil || result.State != target.Committed || !errors.Is(escaped(sample...), target.ErrClosed) {
		return fmt.Errorf("commit or writer lifetime: %v", err)
	}
	if err = skip(ctx, f, key); err != nil {
		return err
	}
	key.Descriptor = "other"
	called := false
	_, err = target.WriteClaimed(ctx, f, key, func(target.Writer[Row]) (target.Draft, error) {
		called = true
		return draft(), nil
	})
	if called || !errors.Is(err, target.ErrReceipt) {
		return errors.New("descriptor mismatch accepted")
	}
	return nil
}

func skip(ctx context.Context, f Fixture, key target.Key) error {
	called := false
	result, err := target.WriteClaimed(ctx, f, key, func(target.Writer[Row]) (target.Draft, error) {
		called = true
		return draft(), nil
	})
	if called || err != nil || result.State != target.AlreadyDone || result.Receipt.Draft != draft() {
		return fmt.Errorf("expected matching receipt without replay: %v", err)
	}
	return check(ctx, f, key, true)
}

// LostCommit requires a transport fault on the committing session of faulty.
// Reconciliation always uses the independent healthy store.
func LostCommit(ctx context.Context, healthy Fixture, faulty target.Store[Row], dropped func() bool, prefix string) error {
	key := target.Key{ID: prefix + "lost", Descriptor: "v1"}
	result, err := target.WriteClaimed(ctx, faulty, key, func(write target.Writer[Row]) (target.Draft, error) {
		return draft(), write(sample...)
	})
	if !dropped() || err == nil || result.State != target.Unknown {
		return fmt.Errorf("commit response was not lost or not classified unknown: %v", err)
	}
	return skip(ctx, healthy, key)
}

// Serialization holds an old transaction open with its receipt sealed but
// invisible, then observes an actual lock wait before allowing it to finish.
func Serialization(ctx context.Context, f Fixture, prefix string, commit bool) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	key := target.Key{ID: fmt.Sprintf("%swait%t", prefix, commit), Descriptor: "v1"}
	old, err := f.Begin(ctx)
	if err != nil {
		return err
	}
	released := false
	defer func() {
		if !released {
			_ = old.Rollback()
		}
	}()
	if err = old.Claim(ctx, key); err != nil {
		return err
	}
	n, err := old.Append(ctx, sample)
	if err != nil || n.Warning || n.Affected != int64(len(sample)) {
		return fmt.Errorf("old transaction write: %v", err)
	}
	if err = old.Complete(ctx, target.Receipt{Key: key, Draft: draft()}); err != nil {
		return err
	}
	if err = check(ctx, f, key, false); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		called := false
		result, e := target.WriteClaimed(ctx, f, key, func(write target.Writer[Row]) (target.Draft, error) {
			called = true
			return draft(), write(sample...)
		})
		want := target.Committed
		if commit {
			want = target.AlreadyDone
		}
		if e == nil && (result.State != want || called == commit) {
			e = errors.New("incorrect serialized outcome")
		}
		done <- e
	}()
	wait, stop := context.WithTimeout(ctx, 4*time.Second)
	observed := f.WaitForClaim(wait, old)
	stop()
	released = true
	if commit && observed == nil {
		err = old.Commit()
	} else {
		err = old.Rollback()
	}
	return errors.Join(observed, err, <-done, check(ctx, f, key, true))
}
