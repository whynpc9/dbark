package load

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/failure"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/target"
)

// The caller supplies an entire keyed read or one immutable in-memory batch
// from the current heap cursor. Never advance the cursor during a retry.
func writeChunk(ctx context.Context, src *capture.Reader, dst Loader, w Work, read func(context.Context, target.Writer[capture.Row]) (target.Draft, error)) (target.Result, error) {
	return retryChunk(ctx, src.Limits, func(ctx context.Context) (target.Result, error) {
		before := target.Result{State: target.NotStarted}
		if err := src.CheckSource(ctx); err != nil {
			return before, err
		}
		if err := dst.Check(ctx); err != nil {
			return before, err
		}
		leave, err := operation.Begin(ctx)
		if err != nil {
			return before, err
		}
		defer leave()
		return target.WriteClaimed(ctx, dst.Store(w), w.Key, func(write target.Writer[capture.Row]) (target.Draft, error) {
			return read(ctx, write)
		})
	})
}

// The first attempt is not given an artificial query timeout. Elapsed time
// still consumes the budget. Subsequent attempts share one absolute deadline
// including backoff, reconnection, validation, reading and writing.
func retryChunk(ctx context.Context, limits config.Limits, attempt func(context.Context) (target.Result, error)) (target.Result, error) {
	deadline := time.Now().Add(time.Duration(limits.RetryBudgetSeconds) * time.Second)
	retries, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	window := 100 * time.Millisecond
	for n := 1; ; n++ {
		run := ctx
		if n > 1 {
			if retries.Err() != nil {
				return target.Result{State: target.NotStarted}, retries.Err()
			}
			run = retries
		}
		result, err := attempt(run)
		if err == nil {
			return result, nil
		}
		kind := failure.Classify(err)
		// Losing the controller always requires coordination. When the
		// writer never began or confirmed rollback, preserve that fact
		// instead of inventing an outstanding chunk in the run cache.
		if kind == failure.Uncertain && !errors.Is(err, ErrGuard) ||
			result.State == target.Unknown && !errors.Is(err, target.ErrReceipt) {
			return result, errors.Join(ErrUnknown, err)
		}
		if result.State != target.RolledBack && result.State != target.NotStarted ||
			kind != failure.Transaction && kind != failure.Connection ||
			n >= limits.RetryMaxAttempts || run.Err() != nil {
			return result, err
		}
		delay := window/2 + time.Duration(rand.Int64N(int64(window/2)))
		window = min(2*window, 2*time.Second)
		if delay >= time.Until(deadline) {
			return result, err
		}
		operation.Retry(ctx, string(kind), n+1, delay)
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-operation.Stopping(ctx):
			return result, operation.ErrStopping
		case <-time.After(delay):
			if time.Until(deadline) <= 0 {
				return result, err
			}
		}
	}
}
