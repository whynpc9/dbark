package sqlprobe

import (
	"context"
	"crypto/tls"
	"errors"
	"time"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/contract"
	"github.com/whynpc9/dbark/internal/target/programs"
)

var required = []string{
	"cgo_disabled", "tls_verify", "authentication", "session_identity", "session_reconnect", "driver_reconnect", "strong_read_route",
	"namespace_guard", "controller_mutex", "disposable_schema", "cleanup", "transactional_ddl", "ddl_reconciliation", "physical_identity",
	"max_rows_unlimited", "max_bind_parameters", "max_statement_bytes", "lob_read_mode", "lob_write_mode", "max_verified_value_bytes", "max_verified_row_bytes",
	"exact_decimal", "unicode", "uuid", "binary", "empty_binary", "null", "empty_string", "local_timestamp", "datetime_offset", "golden_write",
	"auto_commit", "warning_rejection", "transactional_insert_with_ledger", "claim_wait_commit", "claim_wait_rollback", "commit_reconciliation",
	"deadlock_rollback", "cancel_semantics", "query_timeout", "write_strategy", "reliable_chunk_recovery",
}

func run(ctx context.Context, adapter string, d profile.Driver, engine backend, address string, test *programTest, n int) (*profile.Report, bool, error) {
	if n < 1 || n > 16<<20 {
		return nil, false, errValue
	}
	r, err := profile.New(adapter, "target", d)
	if err != nil {
		return nil, false, err
	}
	for _, k := range required {
		r.Record(k, profile.Unverified, "requires a successful live check", "not reached")
	}
	for _, k := range []string{"identity_explicit_insert", "sequence_reseed", "lob_streaming", "temporary_files", "prefetch_memory", "client_platform_matrix"} {
		r.Record(k, profile.Unverified, "outside this probe", "not tested")
	}
	for _, k := range []string{"direct_empty_binary", "bulk_golden_write", "batch_stop_on_error", "transactional_bulk_with_ledger", "bulk_commit_reconciliation"} {
		r.Record(k, profile.Unverified, "requires a successful live check", "not reached")
	}
	programs.Declare(r)
	if adapter == "kingbasees" {
		r.Record("redistribution_license", profile.Unverified, "manual review of the vendor terms required", "no source or binary redistribution decision")
		r.Record("copy", profile.Unverified, "disabled by default", "not tested with the transactional ledger")
	} else {
		r.Record("load_data", profile.Unverified, "disabled by default, including LOCAL and external loaders", "no file or reader registration, no loader SQL")
	}
	if r.Profile.Environment.CGO == "0" {
		r.Record("cgo_disabled", profile.Supported, "current executable only", "CGO_ENABLED=0 in build metadata")
	}
	c, err := pin(ctx, engine, address)
	if c == nil {
		var cert *tls.CertificateVerificationError
		if errors.As(err, &cert) {
			r.Record("tls_verify", profile.Unverified, "trusted CA and IP SAN required", "certificate verification failed before login")
		} else {
			r.Record("authentication", profile.Unverified, "verified TLS and dedicated account required", "connection or login failed")
		}
		return r, false, nil
	}
	c.record(r)
	programs.Mode(r, c.mode, test.mode)
	r.Record("tls_verify", profile.Supported, "native database protocol, loopback IP SAN", "server chain and address verified without plaintext fallback")
	r.Record("authentication", profile.Supported, "disposable test account", "login succeeded")
	if !record(r, "session_identity", "requires an initialized and verified session", "server identity, mode, account, encoding, UTC, isolation and writable route matched", err) {
		return r, false, nil
	}
	defer c.Close()
	f := &fixture{engine: engine, queries: engine.queries(), control: c, address: address, test: test}
	f.exercise(ctx, r, n)
	if rss := target.PeakRSS(); rss > 0 {
		r.Record("process_peak_rss", profile.Supported, "process high-water mark before publication, not a memory bound", "Linux /proc/self/status VmHWM")
		r.VerifiedBytes("process_peak_rss", rss)
	} else {
		r.Record("process_peak_rss", profile.Unverified, "requires Linux process accounting", "not measured")
	}
	return r, ctx.Err() == nil && passed(r), nil
}

func passed(r *profile.Report) bool {
	if r.Profile.Environment.Adapter == "oceanbase_mysql" && !r.Tested("oceanbase_mysql_v1") {
		return false
	}
	if r.Profile.Environment.Adapter == "kingbasees" && (!r.Tested("kingbase_basic_v1") || !r.Tested("kingbase_types_v2") || !r.Tested("kingbase_structure_v3") || !r.Tested("max_identifier_bytes") || !r.Tested("max_decimal_precision")) {
		return false
	}
	for _, k := range required {
		c := r.Profile.Capabilities[k]
		if c.Provenance != "tested" {
			return false
		}
		if k == "transactional_ddl" && c.State == profile.Unsupported {
			continue
		}
		if c.State != profile.Supported {
			return false
		}
	}
	return true
}

func (f *fixture) exercise(ctx context.Context, r *profile.Report, n int) {
	guardErr := f.guard(ctx)
	for _, k := range []string{"namespace_guard", "controller_mutex"} {
		record(r, k, f.lockMethod, "contention, explicit release, transfer and reacquisition verified on two pinned sessions", guardErr)
	}
	if guardErr != nil {
		return
	}
	emptyErr := f.checkEmpty(ctx)
	if emptyErr != nil {
		r.Record("disposable_schema", profile.Unverified, "empty dedicated schema required", "not empty or not inspectable, no changes attempted")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var err error
		if emptyErr == nil {
			err = f.cleanup(cleanup)
		}
		err = errors.Join(err, f.releaseGuards(cleanup))
		if f.lost.Load() {
			for _, k := range []string{"namespace_guard", "controller_mutex", "reliable_chunk_recovery", "write_strategy"} {
				r.Record(k, profile.Unverified, "manual inspection required", "lock continuity lost")
			}
			delete(r.Profile.Environment.Settings, "write_strategy")
		}
		if emptyErr == nil {
			record(r, "cleanup", "only successfully created random names, under both locks", "test tables dropped, empty schema confirmed and both guards released", err)
		}
	}()
	if emptyErr != nil {
		return
	}
	if !record(r, "disposable_schema", "isolated test database and account", "created randomly named objects under both guards", f.setup(ctx)) {
		return
	}
	if probe, ok := f.engine.(interface {
		basic(context.Context, *session, *profile.Report) error
	}); ok {
		if !record(r, "kingbase_basic_v1", "prepared single rows, signed integers, boolean, bounded varchar and numeric(38,8)", "native boundary values and empty string read back exactly, physical cluster identity visible", probe.basic(ctx, f.control, r)) {
			return
		}
	}
	if probe, ok := f.engine.(interface {
		limits(context.Context, *fixture, *profile.Report) error
	}); ok {
		if !record(r, "oceanbase_mysql_v1", "MySQL tenant, exact decimal, stored expression and constrained boolean", "observed size limits, generated value, boolean round-trip and rejected invalid input", probe.limits(ctx, f, r)) {
			return
		}
	}
	implicit, err := f.ddl(ctx)
	if record(r, "ddl_reconciliation", "one-column CREATE, DROP and recreate", "catalog matched expected shape, absence and replacement", err) {
		r.Record("physical_identity", profile.Supported, "one replacement, not a permanent uniqueness guarantee", "physical table ID changed on identical recreate")
		if implicit {
			r.Record("transactional_ddl", profile.Unsupported, "reconcile CREATE TABLE through catalog", "DDL and preceding marker survived explicit rollback")
		} else {
			r.Record("transactional_ddl", profile.Supported, "CREATE TABLE only", "DDL and preceding marker both rolled back")
		}
	}

	connErr := f.reconnect(ctx)
	record(r, "session_reconnect", "fresh physical sessions, no idle reuse", "reconnected, initialized and compared settings with the control session", connErr)
	record(r, "driver_reconnect", "single endpoint", "severed session failed the next read without transparent recovery", connErr)
	record(r, "warning_rejection", "live warning inside an explicit transaction", "server warning surfaced without a driver error, rejected before rollback", f.rejectWarning(ctx))
	f.precision(ctx, r, n)
	f.atomic(ctx, r)
	record(r, "deadlock_rollback", "two pinned workers on two synthetic keys", "one deadlock victim, both workers rolled back, original values unchanged", f.deadlock(ctx))
	for _, name := range []string{"cancel_semantics", "query_timeout"} {
		record(r, name, "row lock wait, cancel or 1500 ms deadline, up to 5 seconds for server cleanup, no immediate cancellation guarantee",
			"observed live transaction and wait, client interruption and transaction disappearance before releasing blocker", f.interrupt(ctx, name == "query_timeout"))
	}
	f.programs(ctx, r)
}

func (f *fixture) precision(ctx context.Context, r *profile.Report, n int) {
	record(r, "max_rows_unlimited", "bounded observation", "4097 ordered records with no gaps and clean EOF", f.seriesCheck(ctx))
	if record(r, "max_bind_parameters", "tested IN predicate, not engine maximum", "last of 1024 bound arguments changed the result", f.bindings(ctx)) {
		c := r.Profile.Capabilities["max_bind_parameters"]
		c.VerifiedCount = maxBindings
		r.Profile.Capabilities["max_bind_parameters"] = c
	}
	record(r, "max_statement_bytes", "tested ceiling for ASCII SQL", "64 KiB statement with final bound operand executed", f.statement(ctx))
	r.VerifiedBytes("max_statement_bytes", maxStatement)
	err := f.golden(ctx, false)
	for _, k := range []string{"golden_write", "exact_decimal", "unicode", "null", "empty_string", "empty_binary", "binary", "uuid", "local_timestamp", "datetime_offset"} {
		record(r, k, "DECIMAL(38,8) text binding, UTF-8, microsecond local time plus separate offset minutes, UUID network bytes",
			"native formatting, hex bytes and NULL predicates matched the golden values", err)
	}
	record(r, "bulk_golden_write", "two tuples per prepared INSERT", "identical native checks passed for the multi-row path", f.golden(ctx, true))
	err = f.directBinary(ctx)
	record(r, "direct_empty_binary", "direct zero-length byte slice binding only", "empty binary and SQL NULL remained distinct", err)
	if errors.Is(err, errValue) {
		r.Evidence.Observations["direct_empty_binary"] = "empty and NULL failed the native distinction check, direct binding disabled"
	}
	err = f.lob(ctx, n)
	for _, k := range []string{"lob_read_mode", "lob_write_mode", "max_verified_value_bytes", "max_verified_row_bytes"} {
		record(r, k, "whole-value binary and ASCII text in the same row, payload bytes only", "native lengths and every committed byte matched", err)
	}
	r.VerifiedBytes("max_verified_value_bytes", int64(n))
	r.VerifiedBytes("max_verified_row_bytes", 2*int64(n))
}

func (f *fixture) atomic(ctx context.Context, r *profile.Report) {
	s := &store{fixture: f}
	err := contract.Atomic(ctx, s, "row")
	record(r, "auto_commit", "read committed, explicit transactions", "server transaction and session IDs matched across claim, rows and receipt, rollback removed both", err)
	record(r, "strong_read_route", f.route, "independent committed reads hid uncommitted rows and matched the final rows and receipt", err)
	record(r, "transactional_insert_with_ledger", "prepared single rows", "rollback, constraint error, writer lifetime, idempotent skip and descriptor mismatch verified", err)
	wait := "TCP relay on old writer, lock wait observed by " + f.waitView
	record(r, "claim_wait_commit", wait, "old commit, new claim conflicted and skipped after matching receipt", s.throughProxy(ctx, "row", false, true))
	record(r, "claim_wait_rollback", wait, "old rollback, new claim wrote exactly once", s.throughProxy(ctx, "row", false, false))
	const loss = "first server reply after COMMIT discarded by TCP proxy, new connection for reconciliation"
	record(r, "commit_reconciliation", loss, "unknown then already_done without replay", s.throughProxy(ctx, "row", true, true))
	s.multi = true
	duplicate := contract.Atomic(ctx, s, "multi")
	record(r, "batch_stop_on_error", "three-tuple prepared INSERT", "duplicate in middle rejected, rollback left no rows or receipt", duplicate)
	err = errors.Join(duplicate, s.throughProxy(ctx, "multi", false, true), s.throughProxy(ctx, "multi", false, false))
	record(r, "transactional_bulk_with_ledger", "ordinary multi-row prepared INSERT only, no loader or bulk LOB", "rollback, constraint error, same transaction IDs and both claim waits passed", err)
	record(r, "bulk_commit_reconciliation", loss, "multi-row commit unknown then already_done without replay", s.throughProxy(ctx, "multi", true, true))
	chooseWrite(r)
}

func chooseWrite(r *profile.Report) {
	tested := func(names ...string) bool {
		for _, k := range names {
			if c := r.Profile.Capabilities[k]; c.State != profile.Supported || c.Provenance != "tested" {
				return false
			}
		}
		return true
	}
	if !tested("auto_commit", "warning_rejection", "strong_read_route", "transactional_insert_with_ledger", "claim_wait_commit", "claim_wait_rollback", "commit_reconciliation", "golden_write") {
		return
	}
	r.Record("reliable_chunk_recovery", profile.Supported, "tested tenant or database, prepared row shape only", "unique claim serialized and ambiguous commit reconciled")
	path := "prepared_row"
	if tested("bulk_golden_write", "batch_stop_on_error", "transactional_bulk_with_ledger", "bulk_commit_reconciliation") {
		path = "prepared_multirow"
	}
	r.Profile.Environment.Settings["write_strategy"] = path
	r.Record("write_strategy", profile.Supported, "tested prepared shapes only, no external loader", path)
}
