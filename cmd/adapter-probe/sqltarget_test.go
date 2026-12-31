//go:build kingbasees || oceanbase

package main_test

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/testkit"
)

func checkSQLTarget(t *testing.T, kind, tag string, driver profile.Driver) {
	t.Helper()
	d := testkit.StartSQLTarget(t, kind)
	bin := testkit.BuildTagged(t, "adapter-probe", tag)
	dsn := d.URL()
	u, _ := url.Parse(dsn)
	pass, _ := u.User.Password()
	run := func(dir string, trust bool) (testkit.Output, profile.Profile, profile.Evidence) {
		t.Helper()
		args := []string{"--target", kind, "--disposable-loopback", "--dsn-env", "DBARK_TARGET_URL", "--out", dir}
		if trust {
			args = append(args, "--ca-file", d.CAFile)
		}
		work := t.TempDir()
		out := bin.RunIn(t, work, []string{"DBARK_TARGET_URL=" + dsn, "TMPDIR=" + work, "HOME=" + work}, args...)
		if files, err := os.ReadDir(work); err != nil || len(files) != 0 {
			t.Fatal("unexpected driver artifacts")
		}
		p, e := readReport(t, dir, out, d.Database, pass, "dbark_probe", "dbark_t", "kingbase://", "oceanbase://", "00112233", "BEGIN PRIVATE KEY")
		return out, p, e
	}
	out, blocked, e := run(filepath.Join(t.TempDir(), "untrusted"), false)
	if out.Code != 3 || blocked.Capabilities["authentication"].State != profile.Unverified || e.Observations["tls_verify"] != "certificate verification failed before login" || e.Observations["disposable_schema"] != "not reached" {
		t.Fatal("untrusted endpoint must fail before login or DDL")
	}
	root := os.Getenv("DBARK_TARGET_EVIDENCE")
	if root == "" {
		root = t.TempDir()
	}
	out, p, e := run(filepath.Join(root, kind), true)
	if out.Code != 0 || !strings.Contains(out.Stdout, "target_contract_passed") {
		for k, c := range p.Capabilities {
			if c.State != profile.Supported {
				t.Log(k, c.State, e.Observations[k])
			}
		}
		t.Fatalf("unexpected target status, exit=%d", out.Code)
	}
	env := p.Environment
	if env.Adapter != kind || env.Driver != driver || env.Role != "target" || env.CGO != "0" || env.ProductVersion == "" || env.ProductVersion == "unverified" || env.Settings["write_strategy"] != "prepared_multirow" {
		t.Fatal("target or build not identified")
	}
	for _, k := range []string{"tls_verify", "authentication", "session_identity", "session_reconnect", "driver_reconnect", "strong_read_route",
		"namespace_guard", "controller_mutex", "disposable_schema", "cleanup", "ddl_reconciliation", "physical_identity", "warning_rejection",
		"exact_decimal", "unicode", "uuid", "binary", "empty_binary", "empty_string", "null", "local_timestamp", "datetime_offset",
		"golden_write", "bulk_golden_write", "auto_commit", "max_rows_unlimited", "batch_stop_on_error", "transactional_insert_with_ledger",
		"transactional_bulk_with_ledger", "claim_wait_commit", "claim_wait_rollback", "commit_reconciliation", "bulk_commit_reconciliation",
		"reliable_chunk_recovery", "cancel_semantics", "query_timeout", "deadlock_rollback", "write_strategy", "lob_read_mode", "lob_write_mode", "cgo_disabled"} {
		if c := p.Capabilities[k]; c.State != profile.Supported || c.Provenance != "tested" {
			t.Errorf("unproven %s", k)
		}
	}
	if p.Capabilities["max_verified_value_bytes"].VerifiedBytes != 8<<20 || p.Capabilities["max_verified_row_bytes"].VerifiedBytes != 16<<20 ||
		p.Capabilities["max_statement_bytes"].VerifiedBytes != 64<<10 || p.Capabilities["max_bind_parameters"].VerifiedCount != 1024 ||
		p.Capabilities["lob_streaming"].State != profile.Unverified {
		t.Fatal("incorrect resource claim")
	}
	prefix := "USE dbark_probe;\n"
	if kind == "kingbasees" {
		prefix = "\\connect dbark_probe\nSET search_path=dbark_probe;\n"
		if env.Mode != "pg" || env.Settings["ora_input_emptystr_isnull"] != "off" || p.Capabilities["transactional_ddl"].State != profile.Supported ||
			p.Capabilities["direct_empty_binary"].State != profile.Unverified || p.Capabilities["direct_empty_binary"].Provenance != "tested" ||
			p.Capabilities["redistribution_license"].State != profile.Unverified || p.Capabilities["copy"].State != profile.Unverified {
			t.Fatal("missing KES mode or unsafe binding, DDL or license claim")
		}
	} else {
		if env.Mode != "MYSQL" || env.Settings["ob_read_consistency"] != "STRONG" || env.Settings["tenant_role"] != "PRIMARY" ||
			env.Settings["tenant_id"] == "" || env.Settings["tenant_name_sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("dbark_t"))) ||
			env.Settings["load_data"] != "disabled" || env.Settings["external_loader"] != "disabled" || p.Capabilities["load_data"].State != profile.Unverified ||
			p.Capabilities["transactional_ddl"].State != profile.Unsupported || p.Capabilities["direct_empty_binary"].State != profile.Supported {
			t.Fatal("missing OB tenant, consistency, binding or implicit DDL observation")
		}
	}
	d.Admin(t, prefix+"CREATE TABLE do_not_touch(id INT PRIMARY KEY); INSERT INTO do_not_touch VALUES (42);")
	out, blocked, e = run(filepath.Join(t.TempDir(), "occupied"), true)
	if out.Code != 3 || blocked.Capabilities["disposable_schema"].State != profile.Unverified || blocked.Capabilities["namespace_guard"].State != profile.Supported ||
		blocked.Capabilities["controller_mutex"].State != profile.Supported || e.Observations["cleanup"] != "not reached" ||
		e.Observations["golden_write"] != "not reached" || d.Admin(t, prefix+"SELECT id FROM do_not_touch;") != "42" {
		t.Fatal("must refuse occupied schema before DDL and leave existing tables untouched")
	}
}
