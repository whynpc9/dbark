package load

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/failure"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/target"
)

func TestRetryOnlyConfirmedOutcomes(t *testing.T) {
	deadlock := &mssql.Error{Number: 1205, Message: "NEVER_LOG"}
	for _, tc := range []struct {
		name    string
		state   target.State
		err     error
		calls   int
		unknown bool
	}{
		{"deadlock", target.RolledBack, deadlock, 4, false},
		{"connection_before_begin", target.NotStarted, driver.ErrBadConn, 4, false},
		{"connection_after_rollback", target.RolledBack, driver.ErrBadConn, 4, false},
		{"uncertain_commit", target.Unknown, driver.ErrBadConn, 1, true},
		{"ambiguous_state", target.NotStarted, &pgconn.PgError{Code: "08007"}, 1, true},
		{"unconfirmed_rollback", target.Unknown, deadlock, 1, true},
		{"guard_lost", target.RolledBack, errors.Join(ErrGuard, deadlock), 1, false},
		{"guard_lost_during_commit", target.Unknown, ErrGuard, 1, true},
		{"receipt", target.Unknown, target.ErrReceipt, 1, false},
		{"auth", target.NotStarted, &mssql.Error{Number: 18456}, 1, false},
		{"constraint", target.RolledBack, &pgconn.PgError{Code: "23505"}, 1, false},
		{"quota", target.RolledBack, failure.ErrLimit, 1, false},
		{"identity", target.NotStarted, artifact.ErrInvalid, 1, false},
		{"lost_epoch", target.RolledBack, errors.Join(failure.ErrContinuity, driver.ErrBadConn), 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var log bytes.Buffer
				ctx, c := operation.Start(t.Context(), &log)
				defer c.Close()
				n := 0
				last := time.Now()
				_, err := retryChunk(ctx, config.Limits{RetryMaxAttempts: 4, RetryBudgetSeconds: 10}, func(ctx context.Context) (target.Result, error) {
					if n > 0 {
						low := 50 * time.Millisecond << (n - 1)
						if elapsed := time.Since(last); elapsed < low || elapsed >= 2*low {
							t.Fatalf("unexpected backoff %v at retry %d", elapsed, n)
						}
					}
					n++
					last = time.Now()
					return target.Result{State: tc.state}, tc.err
				})
				if n != tc.calls || !errors.Is(err, tc.err) || errors.Is(err, ErrUnknown) != tc.unknown ||
					strings.Contains(log.String(), "NEVER_LOG") || strings.Count(log.String(), "retry class=") != tc.calls-1 {
					t.Fatalf("attempts %d err %v log %q", n, err, log.String())
				}
			})
		})
	}
}

func TestRetryDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := config.Limits{RetryMaxAttempts: 100, RetryBudgetSeconds: 1}
		attempts := 0
		start := time.Now()
		_, err := retryChunk(t.Context(), limits, func(ctx context.Context) (target.Result, error) {
			attempts++
			if attempts == 1 {
				time.Sleep(700 * time.Millisecond)
				return target.Result{State: target.NotStarted}, driver.ErrBadConn
			}
			<-ctx.Done()
			return target.Result{State: target.RolledBack}, ctx.Err()
		})
		if attempts != 2 || time.Since(start) != time.Second || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("attempts %d duration %v err %v", attempts, time.Since(start), err)
		}
		attempts = 0
		_, err = retryChunk(t.Context(), limits, func(ctx context.Context) (target.Result, error) {
			attempts++
			time.Sleep(2 * time.Second)
			if ctx.Err() != nil {
				t.Fatal("initial attempt truncated")
			}
			return target.Result{State: target.NotStarted}, driver.ErrBadConn
		})
		if attempts != 1 || !errors.Is(err, driver.ErrBadConn) {
			t.Fatal("started a retry outside budget")
		}
	})
}

func TestRetryStopsAfterCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		res, err := retryChunk(t.Context(), config.Limits{RetryMaxAttempts: 5, RetryBudgetSeconds: 1}, func(ctx context.Context) (target.Result, error) {
			attempts++
			if attempts == 1 {
				return target.Result{State: target.NotStarted}, driver.ErrBadConn
			}
			return target.Result{State: target.Committed}, nil
		})
		if err != nil || res.State != target.Committed || attempts != 2 {
			t.Fatal("retry did not stop on acknowledgement")
		}
	})
}
