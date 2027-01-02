package profile_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/profile"
)

func programReport() *profile.Report {
	r := &profile.Report{
		Profile: profile.Profile{FormatVersion: 1, Environment: profile.Environment{Adapter: "fixture", Settings: map[string]string{}},
			EvidenceFile: "evidence.json", Capabilities: map[string]profile.Capability{}, Programs: &profile.Programs{}},
		Evidence: profile.Evidence{FormatVersion: 1, ObservedAt: time.Unix(1234, 0).UTC(), Observations: map[string]string{},
			ExecutableSHA256: strings.Repeat("ab", 32)},
	}
	for _, k := range profile.ProgramItems {
		r.Record(k, profile.Supported, "synthetic", "matched")
	}
	r.SetFunctions([]string{"NOW", "abs", "now"}, []string{"CAST"}, []string{"DBMS_LOB.SUBSTR"})
	return r
}

func publish(t *testing.T, r *profile.Report) (string, profile.Report, error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "p")
	if err := r.Publish(dir); err != nil {
		t.Fatal(err)
	}
	got, err := profile.Read(filepath.Join(dir, "profile.json"))
	return dir, got, err
}

func TestProgramVerdict(t *testing.T) {
	_, r, err := publish(t, programReport())
	if err != nil || len(r.ProgramRestrictions()) != 0 || r.Profile.Programs.Restricted || r.Profile.Programs.FunctionCount != 4 {
		t.Fatal("complete report restricted", err, r.ProgramRestrictions())
	}
	if !r.Functions.Has("Now") || !r.Functions.Has("cast") || !r.Functions.Has("dbms_lob.substr") || r.Functions.Has("substr") {
		t.Fatal("wrong function lookup")
	}
	for _, tc := range []struct {
		name   string
		change func(*profile.Report)
		want   []string
	}{
		{"leaky sandbox", func(r *profile.Report) {
			r.Record("prog_sandbox_isolation", profile.Unsupported, "synthetic", "reached")
		}, []string{"prog_sandbox_isolation"}},
		{"unproven sandbox", func(r *profile.Report) {
			r.Record("prog_sandbox_isolation", profile.Unverified, "synthetic", "not reached")
		}, []string{"prog_sandbox_isolation"}},
		{"wrong mode", func(r *profile.Report) {
			r.Record("prog_instance_mode", profile.Unsupported, "synthetic", "oracle")
		}, []string{"prog_instance_mode"}},
		{"no function list", func(r *profile.Report) { r.Functions = nil }, []string{"prog_function_list"}},
		{"unknown validity", func(r *profile.Report) {
			r.Record("prog_object_status", profile.Unverified, "synthetic", "failed")
		}, []string{"prog_object_status"}},
		// Known to be unreadable is a fact that the caller can handle.
		{"no validity readback", func(r *profile.Report) {
			r.Record("prog_object_status", profile.Unsupported, "synthetic", "always valid")
		}, []string{}},
	} {
		in := programReport()
		tc.change(in)
		_, r, err := publish(t, in)
		if err != nil || !slices.Equal(r.ProgramRestrictions(), tc.want) || r.Profile.Programs.Restricted != (len(tc.want) > 0) {
			t.Errorf("%s: %v, %v", tc.name, err, r.ProgramRestrictions())
		}
	}
}

func TestProgramFilesAreBound(t *testing.T) {
	dir, _, _ := publish(t, programReport())
	path := filepath.Join(dir, "functions.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), `"abs"`, `"abz"`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := profile.Read(filepath.Join(dir, "profile.json")); err == nil {
		t.Fatal("altered function list accepted")
	}
	for _, name := range []string{"functions.json", "evidence.json"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		r, err := profile.Read(filepath.Join(dir, "profile.json"))
		if err != nil || len(r.ProgramRestrictions()) == 0 {
			t.Fatal("incomplete report admitted programs", name, err)
		}
	}

	// An item without the section would be a verdict that nobody derived.
	in := programReport()
	in.Profile.Programs, in.Functions = nil, nil
	if _, _, err := publish(t, in); err == nil {
		t.Fatal("program items accepted without a verdict")
	}
}

// Accepted pilots bind these identifiers. Reading them must not change, and
// they must never admit programs.
func TestEarlierProfilesKeepTheirIdentity(t *testing.T) {
	for _, path := range []string{"dm8/gateway", "targets/kingbasees", "targets/oceanbase_mysql"} {
		r, err := profile.Read(filepath.Join("../../evidence", path, "profile.json"))
		if err != nil || r.Profile.ID == "" || r.Profile.Programs != nil || !r.Tested("cleanup") {
			t.Fatal("accepted profile rejected", path, err)
		}
		if got := r.ProgramRestrictions(); !slices.Equal(got, []string{"programs_not_probed"}) {
			t.Fatal("profile without program checks admitted", path, got)
		}
	}
}

// The newer profiles add program items and must not change what table
// planning sees.
func TestMeasuredProgramProfiles(t *testing.T) {
	for name, earlier := range map[string]string{
		"dm8": "dm8/gateway", "kingbasees": "targets/kingbasees", "oceanbase_mysql": "targets/oceanbase_mysql",
	} {
		r, err := profile.Read(filepath.Join("../../evidence/programmability", name, "profile.json"))
		if err != nil || r.Profile.Environment.Adapter != name || len(r.ProgramRestrictions()) != 0 || !r.Functions.Has("coalesce") {
			t.Fatal("measured program profile rejected", name, err, r.ProgramRestrictions())
		}
		old, err := profile.Read(filepath.Join("../../evidence", earlier, "profile.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range profile.ProgramItems {
			if r.Profile.Capabilities[k].State == profile.Unverified {
				t.Errorf("%s: %s left open", name, k)
			}
		}
		for k, c := range old.Profile.Capabilities {
			if got := r.Profile.Capabilities[k]; got.State != c.State || got.Provenance != c.Provenance {
				t.Errorf("%s: %s changed from %s to %s", name, k, c.State, got.State)
			}
		}
	}
}
