// Package failure classifies operational errors without exposing driver
// messages. The transaction result must independently authorize a retry.
package failure

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"syscall"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/spool"
	"github.com/whynpc9/dbark/internal/target"
)

type Class string

const (
	Transaction Class = "transaction"
	Connection  Class = "connection"
	Uncertain   Class = "unknown"
	Permanent   Class = "permanent"
	Resource    Class = "resource"
	Integrity   Class = "integrity"
)

var (
	ErrUnknown    = errors.New("target outcome requires reconciliation")
	ErrGuard      = errors.New("controller lock lost")
	ErrLimit      = errors.New("transfer exceeds configured limits")
	ErrContinuity = errors.New("source continuity cannot be established")
)

// Classify favors unresolved outcomes over all other failures. Codes are
// allowlisted. A constraint violation never becomes retryable because of
// words (or numbers) in a localized diagnostic.
func Classify(err error) Class {
	switch {
	case errors.Is(err, ErrUnknown), errors.Is(err, ErrGuard):
		return Uncertain
	case errors.Is(err, artifact.ErrInvalid), errors.Is(err, target.ErrReceipt), source.IsCertificateError(source.SQLServer, err):
		return Integrity
	case errors.Is(err, ErrLimit), errors.Is(err, spool.ErrLimit), errors.Is(err, multiset.ErrBudget),
		errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT), errors.Is(err, syscall.ENOMEM):
		return Resource
	case errors.Is(err, ErrContinuity), errors.Is(err, context.Canceled):
		return Permanent
	case errors.Is(err, context.DeadlineExceeded):
		// A driver dial timeout matches DeadlineExceeded even while the
		// caller is still active. Callers check their own context separately.
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" && errors.Is(op.Err, context.DeadlineExceeded) {
			return Connection
		}
		return Permanent
	}
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		code := state.SQLState()
		switch code {
		case "40001", "40P01":
			return Transaction
		case "40003", "08007":
			return Uncertain
		case "08000", "08001", "08003", "08006", "08S01":
			return Connection
		}
		if len(code) == 5 && code[:2] == "53" {
			return Resource
		}
		return Permanent
	}
	// go-mssqldb severs the connection for these types. StreamError
	// stores InnerError without an Unwrap method.
	var stream mssql.StreamError
	var fatal mssql.ServerError
	if errors.As(err, &stream) || errors.As(err, &fatal) {
		return Connection
	}
	var server interface{ SQLErrorNumber() int32 }
	if errors.As(err, &server) {
		switch server.SQLErrorNumber() {
		case 1205, 3960:
			return Transaction
		case 64, 233, 10053, 10054, 10060:
			return Connection
		case 701, 802, 1101, 1105, 1204, 8645, 9002:
			return Resource
		}
		return Permanent
	}
	if vendor != nil {
		if kind, ok := vendor(err); ok {
			return kind
		}
	}
	var network *net.OpError
	if errors.As(err, &network) || errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return Connection
	}
	return Permanent
}

// Optional drivers stay out of untagged binaries.
var vendor func(error) (Class, bool)
