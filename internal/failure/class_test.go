package failure

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/target"
)

func TestClassification(t *testing.T) {
	pg := func(state string) error { return &pgconn.PgError{Code: state, Message: "sensitive"} }
	ms := func(code int32) error { return mssql.Error{Number: code, Message: "sensitive"} }
	tests := map[Class][]error{
		Transaction: {ms(1205), ms(3960), pg("40001"), pg("40P01")},
		Connection:  {driver.ErrBadConn, pg("08006"), ms(10054), mssql.StreamError{InnerError: syscall.ECONNRESET}},
		Uncertain:   {errors.Join(ErrUnknown, driver.ErrBadConn), ErrGuard, pg("40003"), pg("08007")},
		Permanent:   {ms(18456), ms(229), ms(2627), pg("42501"), pg("08004"), pg("22003"), pg("23505"), pg("0A000"), errors.New("deadlock 1205, SQLSTATE 40001"), context.Canceled},
		Resource:    {syscall.ENOSPC, multiset.ErrBudget, ms(1105), pg("53100"), pg("53200")},
		Integrity:   {artifact.ErrInvalid, target.ErrReceipt, errors.Join(artifact.ErrInvalid, driver.ErrBadConn)},
	}
	for kind, tests := range tests {
		for i, err := range tests {
			if got := Classify(fmt.Errorf("wrapped: %w", err)); got != kind {
				t.Errorf("%s[%d] classified as %s", kind, i, got)
			}
		}
	}
}

func TestDriverDialTimeout(t *testing.T) {
	// Expire only the dialer's budget, before it can touch the loopback port.
	dialer := net.Dialer{Deadline: time.Unix(1, 0)}
	conn, err := dialer.DialContext(t.Context(), "tcp", "127.0.0.1:1")
	if err == nil {
		conn.Close()
		t.Fatal("expected dial timeout")
	}
	if t.Context().Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a driver deadline with a live caller, got %v", err)
	}
	if Classify(fmt.Errorf("connect: %w", err)) != Connection {
		t.Fatal("dial timeout was not classified as connection failure")
	}
	if Classify(context.DeadlineExceeded) != Permanent || Classify(errors.Join(ErrContinuity, err)) != Permanent {
		t.Fatal("caller deadline or lost continuity became retryable")
	}
}
