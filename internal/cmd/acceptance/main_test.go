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
