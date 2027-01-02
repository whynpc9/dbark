package sqlprobe

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
)

func TestDisposableEndpoint(t *testing.T) {
	for _, scheme := range []string{"kingbase", "oceanbase"} {
		user := sandbox
		if scheme == "oceanbase" {
			user += "%40test_tenant"
		}
		dsn := scheme + "://" + user + ":p%27%5C%20%3F%40@127.0.0.1:54321/dbark_probe"
		e, err := parse(dsn, scheme, "")
		if err != nil || e.password != "p'\\ ?@" || e.tls.InsecureSkipVerify || e.tls.ServerName != "127.0.0.1" {
			t.Fatal("dedicated verified endpoint rejected")
		}
		for _, bad := range []string{
			dsn + "?sslmode=disable", dsn + "?allowAllFiles=true", dsn + "?multiStatements=true", dsn + "?", dsn + "#",
			strings.Replace(dsn, user+":", "admin:", 1), strings.Replace(dsn, "127.0.0.1", "database.invalid", 1),
			strings.Replace(dsn, "127.0.0.1", "127.0.0.2", 1), strings.Replace(dsn, ":54321", ":0", 1),
			strings.Replace(dsn, ":54321", "", 1), strings.Replace(dsn, "/dbark_probe", "/prod", 1),
			strings.Replace(dsn, "p%27", "p%00", 1), strings.Replace(dsn, "p%27", "p%0A", 1),
			strings.Replace(dsn, scheme+":", "mysql:", 1),
		} {
			if _, err = parse(bad, scheme, ""); !errors.Is(err, target.ErrDSN) {
				t.Error("unsafe endpoint accepted")
			}
		}
	}
	for _, user := range []string{"dbark_probe", "dbark_probe%40sys", "dbark_probe%40SYS", "dbark_probe%40", "dbark_probe%40a%40b", "dbark_probe%40a%23cluster"} {
		if _, err := parse("oceanbase://"+user+":p@127.0.0.1:2881/dbark_probe", "oceanbase", ""); !errors.Is(err, target.ErrDSN) {
			t.Errorf("accepted missing, system or compound tenant %s", user)
		}
	}
}

// Both program accounts live on the same endpoint and have fixed names.
func TestProgramAccounts(t *testing.T) {
	for scheme, tenant := range map[string]string{"kingbase": "", "oceanbase": "%40test_tenant"} {
		url := func(user string) string {
			return scheme + "://" + user + tenant + ":p@127.0.0.1:54321/" + database(scheme, user)
		}
		main, err := parse(url(sandbox), scheme, "")
		if err != nil {
			t.Fatal(err)
		}
		good := target.Options{Sandbox: url(programSandbox), Business: url(programBusiness)}
		if got, err := accounts(good, scheme, main); err != nil || got.sandbox.address != main.address || got.business.address != main.address {
			t.Fatal("dedicated accounts rejected", err)
		}
		if got, err := accounts(target.Options{}, scheme, main); err != nil || got.sandbox.address != "" {
			t.Fatal("accounts invented", err)
		}
		for _, bad := range []target.Options{
			{Sandbox: good.Sandbox}, {Business: good.Business}, {Sandbox: good.Business, Business: good.Sandbox},
			{Sandbox: url(sandbox), Business: good.Business}, {Sandbox: strings.Replace(good.Sandbox, ":54321", ":54322", 1), Business: good.Business},
			{Sandbox: strings.Replace(good.Sandbox, "127.0.0.1", "database.invalid", 1), Business: good.Business},
		} {
			if _, err := accounts(bad, scheme, main); !errors.Is(err, target.ErrDSN) {
				t.Error("unsafe program accounts accepted", scheme)
			}
		}
	}
	main, _ := parse("oceanbase://dbark_probe%40one:p@127.0.0.1:2881/dbark_probe", "oceanbase", "")
	if _, err := accounts(target.Options{Sandbox: "oceanbase://dbark_sandbox%40two:p@127.0.0.1:2881/dbark_sandbox",
		Business: "oceanbase://dbark_business%40two:p@127.0.0.1:2881/dbark_business"}, "oceanbase", main); !errors.Is(err, target.ErrDSN) {
		t.Error("accounts of another tenant accepted")
	}
}

func TestSessionDrift(t *testing.T) {
	base := identity{"v1", "pg", 17, map[string]string{"ora_input_emptystr_isnull": "off", "session_timezone": "UTC"}}
	for _, mutate := range []func(*identity){
		func(s *identity) { s.version = "v2" }, func(s *identity) { s.mode = "oracle" }, func(s *identity) { s.scope++ },
		func(s *identity) { s.settings["ora_input_emptystr_isnull"] = "on" },
		func(s *identity) { s.settings["ob_read_consistency"] = "WEAK" },
		func(s *identity) { delete(s.settings, "session_timezone") },
	} {
		fresh := base
		fresh.settings = maps.Clone(base.settings)
		if !base.same(fresh) {
			t.Fatal("matching session rejected")
		}
		mutate(&fresh)
		if base.same(fresh) {
			t.Fatal("different physical session admitted")
		}
	}
}

func testReport() *profile.Report {
	return &profile.Report{
		Profile:  profile.Profile{Environment: profile.Environment{Settings: map[string]string{}}, Capabilities: map[string]profile.Capability{}},
		Evidence: profile.Evidence{Observations: map[string]string{}},
	}
}

func TestIndependentEvidenceAndFallback(t *testing.T) {
	r := testReport()
	for _, k := range append([]string{"transactional_bulk_with_ledger", "bulk_golden_write", "batch_stop_on_error", "bulk_commit_reconciliation"}, required...) {
		r.Record(k, profile.Supported, "fixture", "verified")
	}
	r.Record("transactional_ddl", profile.Unsupported, "fixture", "implicit commit")
	if !passed(r) {
		t.Fatal("catalog reconciliation should permit known implicit DDL")
	}
	for _, k := range required {
		saved := r.Profile.Capabilities[k]
		r.Record(k, profile.Unverified, "missing", "missing")
		if passed(r) {
			t.Fatalf("accepted without %s", k)
		}
		r.Profile.Capabilities[k] = saved
	}
	for _, k := range []string{"transactional_bulk_with_ledger", "bulk_golden_write", "batch_stop_on_error", "bulk_commit_reconciliation"} {
		saved := r.Profile.Capabilities[k]
		r.Record(k, profile.Unverified, "missing", "missing")
		chooseWrite(r)
		if r.Profile.Environment.Settings["write_strategy"] != "prepared_row" {
			t.Fatalf("enabled bulk without %s", k)
		}
		r.Profile.Capabilities[k] = saved
	}
	chooseWrite(r)
	if r.Profile.Environment.Settings["write_strategy"] != "prepared_multirow" {
		t.Fatal("verified path not selected")
	}
	other := testReport()
	chooseWrite(other)
	if passed(other) || other.Profile.Environment.Settings["write_strategy"] != "" {
		t.Fatal("another report inherited capabilities")
	}
}

func TestGuardLossIsSticky(t *testing.T) {
	f := fixture{guarded: true}
	f.lost.Store(true)
	if err := f.cleanup(t.Context()); !errors.Is(err, errGuard) {
		t.Fatal("unguarded cleanup")
	}
	if _, err := f.fresh(t.Context(), ""); !errors.Is(err, errGuard) {
		t.Fatal("new writer after guard loss")
	}
}

func TestFailureReportsAreSanitized(t *testing.T) {
	r := testReport()
	for _, err := range []error{target.ErrReceipt, errGuard, context.DeadlineExceeded, errors.New("secret")} {
		if record(r, "key", "limit", "secret", errors.Join(errors.New("secret"), err)) ||
			strings.Contains(r.Evidence.Observations["key"], "secret") || r.Profile.Capabilities["key"].State != profile.Unverified {
			t.Fatal("raw error, optimistic claim or secret persisted")
		}
	}
}
