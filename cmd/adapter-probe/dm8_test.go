//go:build dm8

package main_test

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target/dm8"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestDM8Fixture(t *testing.T) {
	db := testkit.StartDM8(t)
	db.PreparePrograms(t)
	bin := testkit.BuildTagged(t, "adapter-probe", "dm8")
	root := os.Getenv("DBARK_DM8_EVIDENCE")
	if root == "" {
		root = t.TempDir()
	}
	run := func(dir, dsn string, extra ...string) (testkit.Output, profile.Profile, profile.Evidence) {
		t.Helper()
		args := []string{"--target", "dm8", "--disposable-loopback", "--dsn-env", "DM8_TEST_URL", "--out", dir}
		work := t.TempDir()
		sandbox, business := db.ProgramURLs(dsn)
		got := bin.RunIn(t, work, []string{"DM8_TEST_URL=" + dsn, "DM8_SANDBOX_URL=" + sandbox, "DM8_BUSINESS_URL=" + business, "HOME=" + work, "TMPDIR=" + work}, append(args, extra...)...)
		if files, err := os.ReadDir(work); err != nil || len(files) != 0 {
			t.Fatal("unexpected driver log or residual temporary file")
		}
		u, _ := url.Parse(dsn)
		secret, _ := u.User.Password()
		p, e := readReport(t, dir, got, db.Database, secret, u.Host, "DBARK_PROBE", "DBARK_SANDBOX", "DBARK_BUSINESS", "DBARK_WITNESS", "dm://", "dm+tls://", "dbark_probe", "0011223344")
		return got, p, e
	}
	got, p, e := run(filepath.Join(root, "direct"), db.URL())
	if got.Code != 3 || !strings.Contains(got.Stdout, "target_contract_blocked") || p.Capabilities["tls_verify"].State != profile.Unverified {
		t.Fatalf("unverified direct transport must block the profile, exit=%d", got.Code)
	}
	for _, k := range []string{"cleanup", "claim_wait_commit", "claim_wait_rollback", "commit_reconciliation", "bulk_commit_reconciliation", "reliable_chunk_recovery"} {
		if p.Capabilities[k].State != profile.Supported {
			t.Errorf("direct %s: %s", k, e.Observations[k])
		}
	}
	// Without the extra accounts nothing is claimed and the profile cannot
	// be used for programs.
	if got := p.Programs; got == nil || !got.Restricted || p.Capabilities["prog_sandbox_isolation"].State != profile.Unverified ||
		e.Observations["prog_sandbox_isolation"] != "not reached" {
		t.Error("program claims without the sandbox account")
	}
	directFingerprint := p.EnvironmentFingerprint
	gateway, ca := db.Gateway(t)
	untrusted, rejected, rejection := run(filepath.Join(t.TempDir(), "untrusted"), gateway)
	if untrusted.Code != 3 || rejection.Observations["tls_verify"] != "certificate verification failed before login" ||
		rejected.Capabilities["authentication"].State != profile.Unverified || rejection.Observations["disposable_schema"] != "not reached" {
		t.Fatal("untrusted gateway must fail before login or DDL")
	}
	sandboxFlags := []string{"--ca-file", ca, "--sandbox-dsn-env", "DM8_SANDBOX_URL", "--business-dsn-env", "DM8_BUSINESS_URL"}
	got, p, e = run(filepath.Join(root, "gateway"), gateway, sandboxFlags...)
	checkPrograms(t, filepath.Join(root, "gateway"), got, e)
	// The native client sees no leftovers and the protected row unchanged.
	db.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER IN ('DBARK_SANDBOX','DBARK_PROBE') AND OBJECT_TYPE<>'SCH')=0
		AND (SELECT COUNT(*) FROM DBARK_BUSINESS.DBARK_WITNESS WHERE ID=1 AND V=1)=1 AND (SELECT COUNT(*) FROM DBARK_BUSINESS.DBARK_WITNESS)=1`)
	if got.Code != 0 || !strings.Contains(got.Stdout, "target_contract_passed") || p.Capabilities["tls_verify"].State != profile.Supported ||
		p.Capabilities["native_tls_verify"].State != profile.Unverified || p.EnvironmentFingerprint == directFingerprint {
		for name, c := range p.Capabilities {
			if c.State != profile.Supported {
				t.Log(name, c.State, e.Observations[name])
			}
		}
		t.Fatalf("unexpected TLS gateway result, exit=%d", got.Code)
	}
	if p.Environment.Adapter != "dm8" || p.Environment.Role != "target" || p.Environment.Driver != dm8.Driver ||
		p.Environment.ProductVersion == "unverified" || p.Environment.CGO != "0" || p.Environment.Settings["encoding"] != "UTF-8" || p.Environment.Settings["write_strategy"] != "parameter_array" {
		t.Fatal("missing target identity")
	}
	for _, k := range []string{"authentication", "strong_read_route", "driver_reconnect", "session_reconnect", "cancel_semantics", "query_timeout",
		"namespace_guard", "controller_mutex", "disposable_schema", "cleanup", "ddl_reconciliation", "physical_identity",
		"auto_commit", "max_rows_unlimited", "batch_stop_on_error", "transactional_insert_with_ledger", "transactional_bulk_with_ledger",
		"claim_wait_commit", "claim_wait_rollback", "commit_reconciliation", "bulk_commit_reconciliation", "deadlock_rollback",
		"reliable_chunk_recovery", "write_strategy", "golden_write", "bulk_golden_write", "exact_decimal", "unicode", "empty_string", "empty_binary",
		"binary", "null", "uuid", "local_timestamp", "datetime_offset", "lob_read_mode", "lob_write_mode", "max_bind_parameters", "max_statement_bytes",
		"max_verified_row_bytes", "max_verified_value_bytes", "cgo_disabled", "core_types_v2", "max_decimal_precision", "max_inline_row_bytes", "checked_projection", "max_identifier_bytes", "integer_structure",
		"identity_explicit_insert", "sequence_reseed", "view_subset_v1"} {
		if c := p.Capabilities[k]; c.State != profile.Supported || c.Provenance != "tested" {
			t.Errorf("%s: %s (%s)", k, c.State, e.Observations[k])
		}
	}
	if p.Capabilities["max_inline_row_bytes"].VerifiedBytes != 7900 || p.Capabilities["max_decimal_precision"].VerifiedCount != 38 ||
		p.Capabilities["transactional_ddl"].State != profile.Unsupported ||
		p.Capabilities["redistribution_license"].State != profile.Unverified || p.Capabilities["lob_streaming"].State != profile.Unverified ||
		p.Capabilities["max_verified_value_bytes"].VerifiedBytes != 8<<20 || p.Capabilities["max_verified_row_bytes"].VerifiedBytes != 16<<20 ||
		p.Capabilities["max_statement_bytes"].VerifiedBytes != 64<<10 || p.Capabilities["max_bind_parameters"].VerifiedCount != 1024 {
		t.Fatal("incorrect DDL, resource or license claim")
	}
	sandboxURL, businessURL := db.ProgramURLs(db.URL())
	checkProgramUsage(t, bin, "dm8", db.URL(), sandboxURL, businessURL)
	// One additional grant is enough to withdraw the sandbox.
	db.Admin(t, "GRANT SELECT ON DBARK_BUSINESS.DBARK_WITNESS TO DBARK_SANDBOX;")
	leaky := filepath.Join(t.TempDir(), "leaky")
	got, p, _ = run(leaky, gateway, sandboxFlags...)
	checkRestricted(t, leaky, got, p, profile.Unsupported, "prog_sandbox_isolation")
	db.Admin(t, "REVOKE SELECT ON DBARK_BUSINESS.DBARK_WITNESS FROM DBARK_SANDBOX;\nGRANT SELECT ANY TABLE TO DBARK_SANDBOX;")
	leaky += "-any"
	got, p, _ = run(leaky, gateway, sandboxFlags...)
	checkRestricted(t, leaky, got, p, profile.Unsupported, "prog_sandbox_isolation")
	// Only the native client seeds this table. A refused probe must not
	// modify existing objects or attempt to clean the test user's schema.
	db.Admin(t, "CREATE TABLE DBARK_PROBE.DO_NOT_TOUCH (ID INT PRIMARY KEY);\nINSERT INTO DBARK_PROBE.DO_NOT_TOUCH VALUES (42);\nCOMMIT;")
	out, blocked, _ := run(filepath.Join(t.TempDir(), "nonempty"), db.URL())
	if out.Code != 3 || blocked.Capabilities["disposable_schema"].State != profile.Unverified ||
		blocked.Capabilities["golden_write"].State != profile.Unverified || blocked.Capabilities["cleanup"].State != profile.Unverified {
		t.Fatal("expected refusal of occupied schema before DDL")
	}
	db.Admin(t, "SELECT 1 / CASE WHEN COUNT(*)=1 THEN 1 ELSE 0 END FROM DBARK_PROBE.DO_NOT_TOUCH WHERE ID=42;")
}

func TestUnsafeDM8Usage(t *testing.T) {
	bin := testkit.BuildTagged(t, "adapter-probe", "dm8")
	const base = "dm://DBARK_PROBE:NEVER_PRINT@127.0.0.1:5236"
	for _, tc := range []struct {
		dsn   string
		flags []string
	}{
		{base, nil},
		{base, []string{"--disposable-loopback", "--source", "postgresql"}},
		{base + "?maxRows=1", []string{"--disposable-loopback"}},
		{base + "?logLevel=debug", []string{"--disposable-loopback"}},
		{strings.Replace(base, "DBARK_PROBE", "SYSDBA", 1), []string{"--disposable-loopback"}},
		{strings.Replace(base, "127.0.0.1", "remote.invalid", 1), []string{"--disposable-loopback"}},
	} {
		out := filepath.Join(t.TempDir(), "profile")
		args := []string{"--target", "dm8", "--dsn-env", "DM8_TEST_URL", "--out", out}
		r := bin.RunEnv(t, []string{"DM8_TEST_URL=" + tc.dsn}, append(args, tc.flags...)...)
		if r.Code != 2 || r.Stdout != "" || strings.Contains(r.Stderr, "NEVER_PRINT") {
			t.Fatal("unsafe URL or missing consent accepted")
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatal("created profile on invalid usage")
		}
	}
}
