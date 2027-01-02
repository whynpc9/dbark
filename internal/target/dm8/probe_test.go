//go:build dm8

package dm8

import (
	"errors"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestDriverLock(t *testing.T) { testkit.CheckArchive(t, Driver) }

func TestDedicatedAccountAndEndpoint(t *testing.T) {
	for _, dsn := range []string{
		"dm://127.0.0.1:5236", "dm://DBARK_PROBE@127.0.0.1:5236",
		"dm://SYSDBA:x@127.0.0.1:5236", "dm://DBARK_PROBE:x@127.0.0.1:0",
		"dm://DBARK_PROBE:x@localhost:5236", "dm://DBARK_PROBE:x@127.0.0.1:5236/OTHER",
		"dm://DBARK_PROBE:x@127.0.0.1:5236?doSwitch=1", "dm://DBARK_PROBE:x@127.0.0.1:5236?svcConfPath=other",
		"dm://DBARK_PROBE:x@127.0.0.1:5236?rwSeparate=1", "dm://DBARK_PROBE:x@127.0.0.1:5236#log",
		"dm://DBARK_PROBE:x%0A@127.0.0.1:5236", "dm+tls://DBARK_PROBE:x@192.0.2.1:5236",
	} {
		if _, err := parse(dsn, ""); !errors.Is(err, errDSN) {
			t.Fatal("expected URL refusal")
		}
	}
	const direct = "dm://DBARK_PROBE_X1:s%3F%40%2F%23@127.0.0.1:5236"
	e, err := parse(direct, "")
	if err != nil || e.password != "s?@/#" || e.gateway != nil {
		t.Fatal("URL credential decoding")
	}
	if _, err = parse(direct, "ignored"); err == nil {
		t.Fatal("ignored trust root")
	}
	e, err = parse(strings.Replace(direct, "dm:", "dm+tls:", 1), "")
	if err != nil || e.gateway == nil || e.gateway.InsecureSkipVerify || e.gateway.ServerName != "127.0.0.1" {
		t.Fatal("unsafe gateway configuration")
	}
}

func TestTargetGatesAndFallback(t *testing.T) {
	fresh := func() *profile.Report {
		r := &profile.Report{
			Profile:  profile.Profile{Environment: profile.Environment{Settings: make(map[string]string)}, Capabilities: make(map[string]profile.Capability)},
			Evidence: profile.Evidence{Observations: make(map[string]string)},
		}
		for _, key := range append([]string{"tls_verify", "cgo_disabled"}, checks...) {
			r.Record(key, profile.Supported, "fixture", "observed")
		}
		r.Record("transactional_ddl", profile.Unsupported, "implicit", "observed")
		return r
	}
	r := fresh()
	selectStrategy(r)
	if !passed(r) || r.Profile.Environment.Settings["write_strategy"] != "parameter_array" {
		t.Fatal("baseline blocked")
	}
	for _, key := range []string{"transactional_bulk_with_ledger", "batch_stop_on_error", "bulk_golden_write", "bulk_commit_reconciliation"} {
		r = fresh()
		r.Record(key, profile.Unverified, "missing", "not observed")
		selectStrategy(r)
		if !passed(r) || r.Profile.Environment.Settings["write_strategy"] != "prepared_row" {
			t.Errorf("%s did not disable batch", key)
		}
	}
	for _, key := range []string{"claim_wait_commit", "claim_wait_rollback", "commit_reconciliation", "strong_read_route", "transactional_insert_with_ledger", "golden_write"} {
		r = fresh()
		r.Record(key, profile.Unverified, "missing", "not observed")
		selectStrategy(r)
		if passed(r) || r.Profile.Environment.Settings["write_strategy"] != "" {
			t.Errorf("%s must block both paths", key)
		}
	}
	for _, key := range []string{"controller_mutex", "namespace_guard", "tls_verify", "cgo_disabled", "ddl_reconciliation", "cleanup", "query_timeout", "cancel_semantics"} {
		r = fresh()
		c := r.Profile.Capabilities[key]
		c.Provenance = "documented"
		r.Profile.Capabilities[key] = c
		if passed(r) {
			t.Errorf("untested %s was accepted", key)
		}
	}
}

func TestSanitizedDiagnostics(t *testing.T) {
	r := &profile.Report{Profile: profile.Profile{Capabilities: make(map[string]profile.Capability)}, Evidence: profile.Evidence{Observations: make(map[string]string)}}
	if record(r, "test", "limit", "success", errors.New("DSN_WITH_SECRET")) || strings.Contains(r.Evidence.Observations["test"], "SECRET") ||
		r.Profile.Capabilities["test"].State != profile.Unverified {
		t.Fatal("untrusted driver message escaped or support overstated")
	}
}

func TestProgramAccountsShareTheEndpoint(t *testing.T) {
	main, err := parse("dm://DBARK_PROBE:p@127.0.0.1:5236", "")
	if err != nil {
		t.Fatal(err)
	}
	const sandbox, business = "dm://DBARK_SANDBOX:p@127.0.0.1:5236", "dm://DBARK_BUSINESS_2:p@127.0.0.1:5236"
	if got, err := programAccounts(target.Options{Sandbox: sandbox, Business: business}, main); err != nil || got.sandbox.compile == nil || main.compile != nil {
		t.Fatal("dedicated accounts rejected", err)
	}
	for _, bad := range []target.Options{
		{Sandbox: sandbox}, {Business: business}, {Sandbox: business, Business: sandbox},
		{Sandbox: "dm://SYSDBA:p@127.0.0.1:5236", Business: business}, {Sandbox: "dm://DBARK_SANDBOX:p@127.0.0.1:5237", Business: business},
		{Sandbox: "dm+tls://DBARK_SANDBOX:p@127.0.0.1:5236", Business: business},
	} {
		if _, err := programAccounts(bad, main); !errors.Is(err, target.ErrDSN) {
			t.Error("unsafe program accounts accepted")
		}
	}
}
