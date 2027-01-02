//go:build dm8 || kingbasees || oceanbase

package main_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Everything else must be supported. No item may stay unverified.
var unsupportedPrograms = map[string][]string{
	"dm8": {"prog_overloading", "prog_transition_tables"},
	"kingbasees": {"prog_autonomous_transaction", "prog_multiple_result_sets", "prog_object_status",
		"prog_procedure_out_parameters"},
	"oceanbase_mysql": {"prog_autonomous_transaction", "prog_default_parameters", "prog_function_out_parameters",
		"prog_instead_of_triggers", "prog_object_recheck", "prog_object_status", "prog_overloading", "prog_refcursor",
		"prog_statement_triggers", "prog_transition_tables", "prog_trigger_recursion"},
}

func checkPrograms(t *testing.T, dir string, out testkit.Output, e profile.Evidence) {
	t.Helper()
	r, err := profile.Read(filepath.Join(dir, "profile.json"))
	if err != nil {
		t.Fatal("published profile rejected", err)
	}
	kind := r.Profile.Environment.Adapter
	for _, k := range profile.ProgramItems {
		want := profile.Supported
		if slices.Contains(unsupportedPrograms[kind], k) {
			want = profile.Unsupported
		}
		if c := r.Profile.Capabilities[k]; c.State != want || c.Provenance != "tested" {
			t.Errorf("%s: %s/%s, %s", k, c.State, c.Provenance, e.Observations[k])
		}
	}
	if len(r.ProgramRestrictions()) != 0 || r.Profile.Programs.Restricted || !strings.Contains(out.Stdout, `"programmability":"verified"`) {
		t.Error("verified sandbox left the profile restricted", r.ProgramRestrictions())
	}
	known := map[string][]string{
		"dm8":             {"ADD_MONTHS", "coalesce", "sum", "dbms_lob.substr"},
		"kingbasees":      {"string_agg", "coalesce", "current_timestamp", "now"},
		"oceanbase_mysql": {"ifnull", "group_concat", "count", "uuid"},
	}[kind]
	for _, name := range known {
		if !r.Functions.Has(name) {
			t.Errorf("missing live function %s", name)
		}
	}
	for _, name := range []string{"charindex", "dbark_no_such_function", ""} {
		if r.Functions.Has(name) {
			t.Errorf("unexpected function %q", name)
		}
	}
}

// The table contract still holds. Only the program verdict may change.
func checkRestricted(t *testing.T, dir string, out testkit.Output, p profile.Profile, state profile.State, want ...string) {
	t.Helper()
	r, err := profile.Read(filepath.Join(dir, "profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Code != 3 || !strings.Contains(out.Stdout, "target_programs_restricted") || !strings.Contains(out.Stdout, `"programmability":"restricted"`) ||
		!slices.Equal(r.ProgramRestrictions(), want) || !p.Programs.Restricted ||
		p.Capabilities["prog_sandbox_isolation"].State != state || p.Capabilities["cleanup"].State != profile.Supported {
		t.Fatalf("unproven sandbox accepted, exit=%d, %v", out.Code, r.ProgramRestrictions())
	}
}

func checkProgramUsage(t *testing.T, bin testkit.Binary, kind, dsn, sandbox, business string) {
	t.Helper()
	env := []string{"A=" + dsn, "B=" + sandbox, "C=" + business}
	for _, flags := range [][]string{
		{"--sandbox-dsn-env", "B"},
		{"--business-dsn-env", "C"},
		{"--sandbox-dsn-env", "C", "--business-dsn-env", "B"},
		{"--sandbox-dsn-env", "A", "--business-dsn-env", "C"},
		{"--sandbox-dsn-env", "MISSING", "--business-dsn-env", "C"},
	} {
		dir := filepath.Join(t.TempDir(), "profile")
		out := bin.RunEnv(t, env, append([]string{"--target", kind, "--disposable-loopback", "--dsn-env", "A", "--out", dir}, flags...)...)
		if out.Code != 2 || out.Stdout != "" || strings.Contains(out.Stderr, "127.0.0.1") {
			t.Fatal("incomplete or swapped program accounts accepted", flags)
		}
	}
}
