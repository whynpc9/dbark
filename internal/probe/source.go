// Package probe contains read-only source contracts. All SQL is fixed here,
// with no object names or SQL supplied by the operator.
package probe

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
)

const MaxValueBytes = 16 << 20

func required(kind string) []string {
	names := []string{
		"authentication", "tls_verify", "session_reconnect", "query_timeout", "cancel_semantics",
		"golden_read", "exact_decimal", "unicode", "empty_string", "local_timestamp",
		"binary", "empty_binary", "uuid", "null", "max_verified_value_bytes", "max_verified_row_bytes",
		"row_ownership", "stream_error", "cgo_disabled",
	}
	if kind == source.SQLServer {
		return append(names, "datetime_offset")
	}
	return append(names, "instant")
}

// RunSource always returns a publishable report when the driver is identified,
// even if some checks are blocked. Its bool is scoped to this source contract.
func RunSource(ctx context.Context, db *sql.DB, kind string, n int) (*profile.Report, bool, error) {
	driver, ok := source.Driver(kind)
	if !ok || n < 1 || n > MaxValueBytes {
		return nil, false, errors.New("invalid source probe parameters")
	}
	r, err := profile.New(kind, "source", driver)
	if err != nil {
		return nil, false, err
	}
	checks := required(kind)
	for _, name := range checks {
		r.Record(name, profile.Unverified, "requires successful live probe", "not reached")
	}
	for _, name := range []string{"strong_read_route", "lob_streaming", "prefetch_memory", "client_platform_matrix"} {
		r.Record(name, profile.Unverified, "outside this source contract", "not tested")
	}
	if r.Profile.Environment.CGO == "0" {
		r.Record("cgo_disabled", profile.Supported, "current executable only", "CGO_ENABLED=0 in build metadata")
	} else {
		r.Record("cgo_disabled", profile.Unverified, "requires a CGO_ENABLED=0 build", "build setting missing or enabled")
	}
	// Acquire a new physical session on every checkout. Keep the observer
	// pinned while the worker is closed and replaced, including after cancel.
	db.SetMaxIdleConns(0)
	db.SetMaxOpenConns(2)
	observer, baseline, err := openSession(ctx, db, kind)
	if err != nil {
		recordConnectionFailure(r, err)
		return r, false, nil
	}
	defer observer.Close()
	env := &r.Profile.Environment
	env.ProductVersion, env.Mode = baseline.version, baseline.mode
	env.Settings["encoding"], env.Settings["collation"] = baseline.encoding, baseline.collation
	r.Record("authentication", profile.Supported, "password login on this server", "login and metadata SELECT succeeded")
	if !baseline.encrypted {
		r.Record("tls_verify", profile.Unsupported, "verified TLS 1.2 or newer required", "server did not report encryption")
		return r, false, nil
	}
	r.Record("tls_verify", profile.Supported, "certificate chain and endpoint name required", "verified handshake and server-reported encryption")
	if !baseline.initialized {
		r.Record("session_reconnect", profile.Unsupported, "source session invariants", "initial settings did not match")
		return r, false, nil
	}
	if kind == source.SQLServer {
		env.Settings["session"] = "NOCOUNT ON, XACT_ABORT ON, ANSI_WARNINGS ON, ARITHABORT ON, TEXTSIZE 2147483647, DATEFORMAT ymd"
	} else {
		env.Settings["session"] = "UTF8, UTC, ISO YMD, pg_catalog, read only"
	}

	golden(ctx, r, observer)
	largeValues(ctx, r, observer, n)
	streamChecks(ctx, r, observer)

	for _, name := range []string{"cancel_semantics", "query_timeout"} {
		worker, s, err := openSession(ctx, db, kind)
		if err != nil {
			r.Record("session_reconnect", profile.Unverified, "requires a new physical connection", "could not initialize or inspect replacement session")
			return r, false, nil
		}
		if s.id == baseline.id || !baseline.matches(s) {
			worker.Close()
			r.Record("session_reconnect", profile.Unsupported, "distinct physical connection required", "session metadata or settings did not match")
			return r, false, nil
		}
		state, result := interrupt(ctx, kind, worker, observer, s.id, name == "query_timeout")
		worker.Close()
		r.Record(name, state, "15-second synthetic wait, separate observer, 3-second observation grace", result)
	}
	r.Record("session_reconnect", profile.Supported, "verified on each new physical connection", "initial and two independent worker sessions matched")
	return r, passed(r, checks), nil
}

// A failed login or an untrusted certificate says nothing about a product's
// support for the remaining capabilities. Never include raw driver messages.
func recordConnectionFailure(r *profile.Report, err error) {
	var cert *tls.CertificateVerificationError
	var pg interface{ SQLState() string }
	var ms interface{ SQLErrorNumber() int32 }
	switch {
	case errors.As(err, &cert):
		r.Record("tls_verify", profile.Unverified, "requires a trusted certificate and matching name", "certificate verification failed")
	case errors.As(err, &pg) && pg.SQLState() == "28P01", errors.As(err, &ms) && ms.SQLErrorNumber() == 18456:
		r.Record("authentication", profile.Unverified, "requires valid credentials", "login rejected")
	default:
		r.Record("authentication", profile.Unverified, "requires login and session metadata access", "connection or session inspection failed")
	}
}

func passed(r *profile.Report, names []string) bool {
	for _, name := range names {
		c := r.Profile.Capabilities[name]
		if c.State != profile.Supported || c.Provenance != "tested" {
			return false
		}
	}
	return true
}
