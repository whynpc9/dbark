package main

import (
	"slices"
	"strings"
	"testing"
)

func TestCompleteMatrix(t *testing.T) {
	r := sqlServerDM8()
	if err := r.validate(); err != nil || len(r.Cases) != 46 {
		t.Fatal(err, len(r.Cases))
	}
	tests := r.tests()
	if !slices.IsSorted(tests) || !slices.Contains(tests, r.Pilot) || len(slices.Compact(tests)) != len(tests) {
		t.Fatal("acceptance must exercise each test once, including the pilot")
	}
	for _, change := range []func(*route){
		func(r *route) { r.Cases = r.Cases[:45] },
		func(r *route) { r.Cases[1] = r.Cases[0] },
		func(r *route) { r.Cases[0].Tests = nil },
		func(r *route) { r.Cases[0].ID = "V16" },
		func(r *route) { r.Source = "postgresql" }, // F07 is required on PG
	} {
		bad := sqlServerDM8()
		change(&bad)
		if bad.validate() == nil {
			t.Error("accepted an incomplete or mislabelled matrix")
		}
	}
}

func TestIndependentPostgresKingbaseSuite(t *testing.T) {
	r, ok := suite("postgresql-kingbasees")
	if !ok || r.validate() != nil || len(r.Cases) != 46 || r.Pilot != "cmd/dbark.TestPilotPostgresKingbase" ||
		r.Tags != "kingbasees" || !slices.Equal(r.Env, []string{"DBARK_INTEGRATION=1", "DBARK_KINGBASEES_INTEGRATION=1"}) {
		t.Fatal("missing independent KingbaseES acceptance suite")
	}
	for _, tc := range r.Cases {
		if len(tc.Tests) == 0 {
			t.Fatal("missing PostgreSQL exercise", tc.ID)
		}
		for _, name := range tc.Tests {
			if strings.Contains(name, "SQLServer") || strings.Contains(name, "DM8") {
				t.Fatal("cross-route test", name)
			}
		}
	}
	tests := r.tests()
	if !slices.Contains(tests, r.Pilot) || !slices.Contains(tests, "cmd/dbark.TestPostgresKingbaseRecovery") ||
		!slices.Contains(tests, "cmd/dbark.TestPostgresKingbaseRecovery/R-T06") || len(slices.Compact(tests)) != len(tests) {
		t.Fatal("missing or duplicate test selectors")
	}
	if got := testCommand(r, []string{"test", "-json"}).Args; !slices.Equal(got, []string{"python3", "scripts/with-gokb.py", "go", "test", "-json"}) {
		t.Fatal("missing licensed driver wrapper", got)
	}
	dm, ok := suite("sqlserver-dm8")
	if !ok || !slices.Equal(testCommand(dm, []string{"test"}).Args, []string{"go", "test"}) {
		t.Fatal("unexpected dependency on the KingbaseES driver")
	}
	if _, ok := suite("postgresql-unknown"); ok {
		t.Fatal("unregistered route fell back to another suite")
	}
}

func TestIndependentCrossRoutes(t *testing.T) {
	for _, pair := range []struct{ name, root, release string }{
		{"sqlserver-kingbasees", "SQLServerKingbase", "Kingbase"},
		{"postgresql-dm8", "PostgresDM8", "DM8"},
		{"sqlserver-oceanbase_mysql", "SQLServerOceanBase", "OceanBase"},
		{"postgresql-oceanbase_mysql", "PostgresOceanBase", "OceanBase"},
	} {
		r, ok := suite(pair.name)
		tag, pilot := r.Target, "cmd/dbark.TestPilot"+pair.root
		if pair.release == "OceanBase" {
			tag, pilot = "oceanbase", "cmd/dbark.Test"+pair.root+"/Pilot"
		}
		if !ok || r.validate() != nil || r.Source+"-"+r.Target != pair.name || tag != r.Tags ||
			!slices.Equal(r.Env, []string{"DBARK_INTEGRATION=1", "DBARK_" + strings.ToUpper(tag) + "_INTEGRATION=1"}) ||
			r.Pilot != pilot {
			t.Fatal("missing independent acceptance suite", pair.name)
		}
		for _, tc := range r.Cases {
			paired := false
			for _, name := range tc.Tests {
				if strings.HasPrefix(name, "cmd/dbark.Test"+pair.root) || name == r.Pilot {
					paired = true
				} else if strings.HasPrefix(name, "cmd/dbark.") && name != "cmd/dbark.Test"+pair.release+"ReleaseExcludesFaults" {
					t.Fatal("borrowed CLI results", pair.name, name)
				}
			}
			if len(tc.Tests) > 0 && !paired {
				t.Fatal("missing paired test", pair.name, tc.ID)
			}
		}
	}
}

func TestRequireObservedPass(t *testing.T) {
	const key = "cmd/dbark.TestResumeSQLServerDM8"
	const sub = key + "/R-T06"
	const pkg = "github.com/whynpc9/dbark/cmd/dbark"
	event := func(name, action string) string {
		return "{\"Package\":\"" + pkg + "\",\"Test\":\"" + name + "\",\"Action\":\"" + action + "\"}\n"
	}
	root := event("TestResumeSQLServerDM8", "pass")
	pass := event("TestResumeSQLServerDM8/R-T06", "pass")
	wanted := []string{key, sub}
	for _, data := range []string{"", root, pass, pass + root + "{", pass + root + event("", "fail"),
		root + event("TestResumeSQLServerDM8/R-T06", "skip"),
		pass + root + event("TestResumeSQLServerDM8/other", "skip"),
		strings.ReplaceAll(pass+root, pkg, "cmd/dbark"), strings.ReplaceAll(pass+root, pkg, "github.com/other/cmd/dbark")} {
		if err := observe(strings.NewReader(data), wanted); err == nil {
			t.Fatal("missing, skipped or failed execution counted as a pass")
		}
	}
	if err := observe(strings.NewReader(pass+root), wanted); err != nil {
		t.Fatal(err)
	}
	// A leaf under a different parent must never satisfy a scenario.
	nested := event("TestResumeSQLServerDM8/identity_and_ledger/plan_approval", "pass") + root
	if observe(strings.NewReader(nested), []string{key, key + "/plan_approval"}) == nil {
		t.Fatal("matched the wrong subtest path")
	}
	if err := observe(strings.NewReader(nested), []string{key, key + "/identity_and_ledger/plan_approval"}); err != nil {
		t.Fatal(err)
	}
}
