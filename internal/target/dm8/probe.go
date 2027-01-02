//go:build dm8

package dm8

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"time"

	"gitee.com/chunanyong/dm"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/contract"
	"github.com/whynpc9/dbark/internal/target/programs"
)

var checks = []string{
	"authentication", "session_reconnect", "strong_read_route", "driver_reconnect", "cancel_semantics", "query_timeout",
	"namespace_guard", "controller_mutex", "disposable_schema", "cleanup",
	"transactional_ddl", "ddl_reconciliation", "physical_identity", "auto_commit", "max_rows_unlimited",
	"batch_stop_on_error", "transactional_insert_with_ledger", "transactional_bulk_with_ledger",
	"claim_wait_commit", "claim_wait_rollback", "commit_reconciliation", "bulk_commit_reconciliation",
	"deadlock_rollback", "reliable_chunk_recovery", "write_strategy",
	"exact_decimal", "unicode", "local_timestamp", "datetime_offset", "uuid", "binary", "null", "empty_string", "empty_binary",
	"golden_write", "bulk_golden_write", "lob_read_mode", "lob_write_mode", "max_verified_value_bytes", "max_verified_row_bytes",
	"max_bind_parameters", "max_statement_bytes", "core_types_v2", "max_decimal_precision", "max_inline_row_bytes",
	"checked_projection", "max_identifier_bytes", "integer_structure", "identity_explicit_insert", "sequence_reseed", "view_subset_v1",
}

// Run emits a profile even for a blocked combination. The current native
// driver cannot prove peer verification, so success of the transaction
// experiment by itself never enables a migration.
func Run(ctx context.Context, o target.Options) (*profile.Report, bool, error) {
	e, err := parse(o.DSN, o.CAFile)
	if err != nil {
		return nil, false, target.ErrDSN
	}
	test, err := programAccounts(o, e)
	if err != nil {
		return nil, false, err
	}
	n := o.ValueBytes
	if n < 1 || n > maxValue || dm.GetDriverVersion() != "8.1.4.200" {
		return nil, false, errSession
	}
	r, err := profile.New("dm8", "target", Driver)
	if err != nil {
		return nil, false, err
	}
	for _, name := range checks {
		r.Record(name, profile.Unverified, "requires a successful live test", "not reached")
	}
	programs.Declare(r)
	r.Record("redistribution_license", profile.Unverified, "manual approval required for source and binaries", "no redistribution decision")
	r.Record("native_tls_verify", profile.Unverified, "driver v1.8.23 skips server certificate verification", "no native TLS claim")
	r.Record("tls_verify", profile.Unverified, "requires a verified external TLS endpoint", "unverified transport; production use blocked")
	for _, name := range []string{"client_platform_matrix", "lob_streaming", "prefetch_memory", "temporary_files"} {
		r.Record(name, profile.Unverified, "outside this probe", "not tested")
	}
	if r.Profile.Environment.CGO == "0" {
		r.Record("cgo_disabled", profile.Supported, "current executable only", "CGO_ENABLED=0 in build metadata")
	} else {
		r.Record("cgo_disabled", profile.Unverified, "requires CGO_ENABLED=0", "build setting missing or enabled")
	}
	db := e.pool()
	defer db.Close()
	c, err := db.Conn(ctx)
	if err != nil {
		var cert *tls.CertificateVerificationError
		if e.gateway != nil && errors.As(err, &cert) {
			r.Record("tls_verify", profile.Unverified, "requires a trusted gateway certificate and matching address", "certificate verification failed before login")
		} else {
			r.Record("authentication", profile.Unverified, "requires a reachable test database and valid credentials", "connection or login failed")
		}
		return r, false, nil
	}
	defer c.Close()
	r.Record("authentication", profile.Supported, "test login only", "password login succeeded")
	base, err := inspect(ctx, c, e.user)
	if base.version != "" {
		programs.Mode(r, fmt.Sprintf("COMPATIBLE_MODE=%d", base.compat), "COMPATIBLE_MODE=0")
	}
	if err != nil {
		record(r, "strong_read_route", "requires a standalone writable NORMAL instance, native mode, UTF-8 and session inspection privileges", "", err)
		return r, false, nil
	}
	base.record(r)
	r.Profile.Environment.Settings["transport"] = "direct disposable loopback"
	if e.gateway != nil {
		r.Profile.Environment.Settings["transport"] = "verified TLS gateway on loopback"
		r.Record("tls_verify", profile.Supported, "TLS 1.2+ to the gateway only; backend link outside this check", "trusted chain and IP address verified before database login")
	}
	f := &fixture{sessions: &sessions{db: db, endpoint: e, base: base, control: c}, test: test}
	f.run(ctx, r, n)
	if n := target.PeakRSS(); n > 0 {
		r.Record("process_peak_rss", profile.Supported, "process high-water mark before publication, not a memory bound", "Linux /proc/self/status VmHWM")
		r.VerifiedBytes("process_peak_rss", n)
	} else {
		r.Record("process_peak_rss", profile.Unverified, "requires Linux process resource accounting", "not measured")
	}
	return r, ctx.Err() == nil && passed(r), nil
}

// A passing probe is scoped to the measured test route. DDL may be
// non-transactional if catalog reconciliation was verified. Native arrays
// are optional when the prepared row path passed every recovery check.
func passed(r *profile.Report) bool {
	for _, key := range append([]string{"cgo_disabled", "tls_verify"}, checks...) {
		switch key {
		case "transactional_ddl":
			if c := r.Profile.Capabilities[key]; c.State == profile.Unsupported && c.Provenance == "tested" {
				continue
			}
		case "transactional_bulk_with_ledger", "bulk_commit_reconciliation", "bulk_golden_write", "batch_stop_on_error":
			continue
		}
		c := r.Profile.Capabilities[key]
		if c.State != profile.Supported || c.Provenance != "tested" {
			return false
		}
	}
	return true
}

// Fixed observations only. Driver messages may contain SQL, data or credentials.
func record(r *profile.Report, key, limit, observation string, err error) bool {
	if err == nil {
		r.Record(key, profile.Supported, limit, observation)
		return true
	}
	state, reason := profile.Unverified, "test did not complete"
	switch {
	case errors.Is(err, errInterrupt):
		state, reason = profile.Unsupported, "client or server termination not confirmed in time"
	case errors.Is(err, errGolden), errors.Is(err, target.ErrIncomplete), errors.Is(err, target.ErrReceipt):
		state, reason = profile.Unsupported, "observed result failed the contract"
	case code(err) != 0:
		reason = fmt.Sprintf("DM error %d", code(err))
	}
	r.Record(key, state, limit, reason)
	return false
}

func (f *fixture) run(ctx context.Context, r *profile.Report, n int) {
	guardErr := f.guard(ctx)
	for _, name := range []string{"namespace_guard", "controller_mutex"} {
		if guardErr != nil {
			r.Record(name, profile.Unverified, "external exclusive orchestration required", "session lock not confirmed; no schema changes attempted")
		} else {
			r.Record(name, profile.Supported, "DBMS_LOCK exclusive controller at 2*schema ID, shared writers at 2*schema ID+1, no lease takeover", "competing controllers timed out, exclusive conversion blocked by a live writer and succeeded after release")
		}
	}
	if guardErr != nil {
		return
	}
	if err := f.empty(ctx); err != nil {
		r.Record("disposable_schema", profile.Unverified, "dedicated empty schema required", "not empty or not inspectable; no changes attempted")
		return
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := errors.Join(f.cleanup(cleanup), f.empty(cleanup))
		if f.lostGuard.Load() {
			for _, k := range []string{"namespace_guard", "controller_mutex"} {
				r.Record(k, profile.Unverified, "requires external exclusive orchestration", "lock continuity lost; inspect the disposable schema manually")
			}
		}
		record(r, "cleanup", "only objects created by this probe", "empty schema confirmed after dropping test objects", err)
	}()
	if !record(r, "disposable_schema", "dedicated empty schema, randomly named objects", "created test tables under both session locks", f.setup(ctx)) {
		return
	}
	connErr := f.reconnect(ctx)
	record(r, "driver_reconnect", "doSwitch=0, driverReconnect=false, single endpoint", "severed session failed its next SELECT without transparent recovery", connErr)
	record(r, "session_reconnect", "new physical sessions only", "fresh connection matched mode, schema, character set, time zone and autocommit", connErr)
	record(r, "max_rows_unlimited", "maxRows=0, rowPrefetch=8, bounded observation", "4097 ordered rows, no gaps and clean EOF", f.noTruncation(ctx))
	f.catalog(ctx, r)
	f.precision(ctx, r, n)
	f.atomic(ctx, r)
	record(r, "deadlock_rollback", "two sessions, two synthetic rows", "observed wait, one DM -6403 victim, both updates rolled back", f.deadlock(ctx))
	for _, name := range []string{"cancel_semantics", "query_timeout"} {
		record(r, name, "observed row lock wait; socket close on cancel or 1500 ms timeout, 3 s grace",
			"worker interrupted and transaction absent from V$TRX while the blocking lock was still held", f.interrupt(ctx, name == "query_timeout"))
	}
	f.programs(ctx, r)
}

func (f *fixture) catalog(ctx context.Context, r *profile.Report) {
	record(r, "view_subset_v1", "native compiled SELECT, signed integer operations and direct catalog dependencies",
		"zero-row CTE, signed division and remainder, integer mean, NULL result and one valid view dependency checked", f.viewProbe(ctx))
	record(r, "identity_explicit_insert", "native signed integer identity with increment 1 and a sealed seed",
		"pinned explicit insert preserved negative, zero and positive IDs, peer and reset session refused explicit IDs, first generated ID matched the seed", f.identityProbe(ctx))
	record(r, "sequence_reseed", "ascending increment 1, NOCYCLE NOCACHE, dedicated sequence",
		"CURRENT VALUE and LAST_NUMBER agreed across sessions, explicit NULL did not allocate, isolated default consumed one value and advanced the catalog", f.sequenceProbe(ctx))
	record(r, "integer_structure", "native integer keys, immediate constraints, virtual expressions and B-tree indexes",
		"all-null duplicates accepted, partial-null duplicate rejected, CHECK and virtual writes enforced, default and generation read back, old orphan rejected, FK actions verified by DML and catalog", f.integerStructure(ctx))
	record(r, "max_identifier_bytes", "quoted UTF-8 table and column identifiers on the tested native-mode server",
		"128 bytes preserved, 129 rejected, quoted keyword and embedded quote round-tripped, ROWID refused as a column", f.identifiers(ctx))
	r.VerifiedBytes("max_identifier_bytes", 128)
	implicit, distinct, err := f.ddl(ctx)
	if !record(r, "ddl_reconciliation", "USER_OBJECTS and USER_TAB_COLUMNS, one-column table", "rename preserved object ID and shape, drop removed it, recreation restored shape", err) {
		return
	}
	if implicit {
		r.Record("transactional_ddl", profile.Unsupported, "CREATE TABLE only; reconcile through catalog", "DDL and preceding DML survived explicit rollback")
	} else {
		r.Record("transactional_ddl", profile.Supported, "CREATE TABLE only", "DDL and preceding DML rolled back together")
	}
	if distinct {
		r.Record("physical_identity", profile.Supported, "USER_OBJECTS.OBJECT_ID; one drop/recreate, not proof of permanent uniqueness", "same name and structure produced distinct object IDs")
	} else {
		r.Record("physical_identity", profile.Unsupported, "requires external exclusion and content verification", "object identity did not distinguish replacement")
	}
}

func (f *fixture) precision(ctx context.Context, r *profile.Report, n int) {
	record(r, "checked_projection", "same-transaction ordered range readback, prepared rows, decimal scale 9 into scale 8",
		"accepted unchanged value, detected silent scale loss despite successful write, confirmed rollback", f.storedProjection(ctx))
	coreErr := f.coreTypes(ctx)
	record(r, "core_types_v2", "prepared rows, finite IEEE binary64, DATE outside 1582-10-05..14, TIME(6), TIMESTAMP(7), offsets -12:59..+14:00",
		"independent BIT, float bits, BINARY, decimal, calendar, clock, local and offset FF7 readback matched", coreErr)
	if record(r, "max_decimal_precision", "verified digits, scales 0 and 38", "negative DECIMAL(38,0) and least positive DECIMAL(38,38) exact via text", coreErr) {
		c := r.Profile.Capabilities["max_decimal_precision"]
		c.VerifiedCount = 38
		r.Profile.Capabilities["max_decimal_precision"] = c
	}
	record(r, "max_inline_row_bytes", "tested payload with an integer key, not the page size or a LOB limit",
		"7900 bytes matched for both BINARY and VARBINARY on separate rows", f.inlineValues(ctx))
	r.VerifiedBytes("max_inline_row_bytes", inlineBytes)
	err := f.golden(ctx, false)
	for _, k := range []string{"golden_write", "exact_decimal", "unicode", "local_timestamp", "datetime_offset", "uuid", "binary", "null", "empty_string", "empty_binary"} {
		record(r, k, "DECIMAL(38,8) via text, UTF-8, six fractional digits, +05:45, UUID network bytes", "independent native SQL formatting, byte and NULL checks matched all golden values", err)
	}
	if record(r, "max_bind_parameters", "tested ceiling for one IN list, not an engine maximum", "last of 1024 parameters changed the result", f.bindings(ctx)) {
		c := r.Profile.Capabilities["max_bind_parameters"]
		c.VerifiedCount = maxBindings
		r.Profile.Capabilities["max_bind_parameters"] = c
	}
	record(r, "max_statement_bytes", "tested ceiling for ASCII SQL, not an engine maximum", "64 KiB statement with final bound operand executed", f.statement(ctx))
	r.VerifiedBytes("max_statement_bytes", maxStatement)
	err = f.lob(ctx, n)
	for _, k := range []string{"lob_read_mode", "lob_write_mode", "max_verified_value_bytes", "max_verified_row_bytes"} {
		record(r, k, "whole-value BLOB and ASCII CLOB, payload bytes only; no streaming claim", "native lengths and every byte of both committed values matched", err)
	}
	r.VerifiedBytes("max_verified_value_bytes", int64(n))
	r.VerifiedBytes("max_verified_row_bytes", int64(n)*2)
}

func (f *fixture) atomic(ctx context.Context, r *profile.Report) {
	s := store{fixture: f, writeDB: f.db}
	err := contract.Atomic(ctx, s, "row")
	record(r, "auto_commit", "outside transaction Y, inside N, read committed", "claim, writes and receipt shared session and transaction stamps; rollback removed both", err)
	record(r, "strong_read_route", "standalone NORMAL only, rwSeparate=0, no replica or cluster claim", "independent read saw no in-flight writes and matched committed rows and receipt", err)
	record(r, "transactional_insert_with_ledger", "prepared row inserts only", "rollback, duplicate rejection, writer revocation, commit and idempotent skip verified", err)
	const wait = "unique claim, competing transaction independently observed in V$TRXWAIT"
	record(r, "claim_wait_commit", wait, "old committed, new claim conflicted, fresh receipt matched and callback skipped", contract.Serialization(ctx, s, "row", true))
	record(r, "claim_wait_rollback", wait, "old rolled back, new claim succeeded and wrote once", contract.Serialization(ctx, s, "row", false))
	const loss = "real TCP reply discarded after forwarding COMMIT; fresh connection used to reconcile"
	record(r, "commit_reconciliation", loss, "unknown then already_done; no replay, one complete set of rows", s.lost(ctx, "row"))
	s.batch = true
	record(r, "batch_stop_on_error", "native array with middle duplicate, continueBatchOnError=false", "DM -6602 surfaced, final row absent before rollback", s.stopOnError(ctx))
	record(r, "bulk_golden_write", "native array, two distinct records", "committed golden values matched native SQL readback", f.golden(ctx, true))
	bulkErr := errors.Join(contract.Atomic(ctx, s, "array"), contract.Serialization(ctx, s, "array", true), contract.Serialization(ctx, s, "array", false))
	record(r, "bulk_commit_reconciliation", loss, "array commit unknown then already_done on fresh verified receipt", s.lost(ctx, "array"))
	record(r, "transactional_bulk_with_ledger", "parameter arrays of three small rows; no LOB bulk claim", "session and transaction stamps, rollback, duplicate error and both claim waits verified", bulkErr)
	selectStrategy(r)
}

func selectStrategy(r *profile.Report) {
	tested := func(keys ...string) bool {
		for _, k := range keys {
			c := r.Profile.Capabilities[k]
			if c.State != profile.Supported || c.Provenance != "tested" {
				return false
			}
		}
		return true
	}
	if !tested("transactional_insert_with_ledger", "auto_commit", "strong_read_route", "claim_wait_commit", "claim_wait_rollback", "commit_reconciliation", "golden_write") {
		return
	}
	r.Record("reliable_chunk_recovery", profile.Supported, "isolated standalone instance and verified row shape only", "unique serialization and reconciliation confirmed for prepared inserts")
	if tested("transactional_bulk_with_ledger", "batch_stop_on_error", "bulk_golden_write", "bulk_commit_reconciliation") {
		r.Profile.Environment.Settings["write_strategy"] = "parameter_array"
		r.Record("write_strategy", profile.Supported, "only tested parameter shapes, pending deployment gates", "native parameter arrays or prepared single rows")
	} else {
		r.Profile.Environment.Settings["write_strategy"] = "prepared_row"
		r.Record("write_strategy", profile.Supported, "array contract incomplete; disable batch path", "prepared single rows only")
	}
}
