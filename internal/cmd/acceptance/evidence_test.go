package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/testkit/pilot"
)

// CI can check the archived evidence even on hosts without an authorized
// database image. It cannot certify new test results or replace a real run.
func TestPublishedSQLServerDM8(t *testing.T) {
	const root = "../../.."
	raw, err := os.ReadFile(filepath.Join(root, "evidence/pilot/sqlserver-dm8/acceptance.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Route    string       `json:"route"`
		Scope    string       `json:"scope"`
		Started  time.Time    `json:"started_at"`
		Finished time.Time    `json:"finished_at"`
		Pilot    pilot.Record `json:"pilot"`
		Cases    []struct {
			scenario
			Outcome string `json:"outcome"`
		} `json:"cases"`
	}
	r := sqlServerDM8()
	if artifact.Decode(raw, &doc) != nil || doc.Scope != "restricted_pilot" ||
		doc.Route != r.Source+"-"+r.Target || doc.Started.IsZero() || !doc.Finished.After(doc.Started) {
		t.Fatal("invalid acceptance envelope")
	}
	if err := doc.Pilot.Validate(r.Source, r.Target); err != nil {
		t.Fatal(err)
	}
	p := doc.Pilot
	if p.Evidence != "immutable_source" || p.Observed != 21 || p.Approved != 12 || p.Outside != 9 ||
		!maps.Equal(p.Tables, map[string]int64{"client24": 2, "bill24": 3, "heap24": 5, "empty24": 0}) ||
		!maps.Equal(p.Views, map[string]int64{"lines24": 3, "totals24": 2, "echo24": 5}) {
		t.Fatal("scope or row counts differ from the pilot goldens")
	}
	if p.Conclusion != "passed_with_approved_changes" ||
		!slices.Equal(p.Changes, []string{"reseed_identity", "calendar_gap_1582_10_05_to_14", "utf16_units_to_characters"}) ||
		len(p.Unverified) != 15 || len(p.Pending) != 4 {
		t.Fatal("the approved changes and outstanding site checks must remain visible")
	}
	if len(doc.Cases) != len(r.Cases) {
		t.Fatal("missing scenario results")
	}
	for i, want := range r.Cases {
		got := doc.Cases[i]
		outcome := "passed"
		if len(want.Tests) == 0 {
			outcome = "not_applicable"
		}
		if got.ID != want.ID || got.Point != want.Point || got.Outcome != outcome || !slices.Equal(got.Tests, want.Tests) {
			t.Fatal("stale or unsuccessful evidence for", want.ID)
		}
	}
	files := []string{"sqlserver.sql", "sqlserver-objects.json", "sqlserver-golden.sql", "dm8-golden.sql"}
	if len(doc.Pilot.Inputs) != len(files) || doc.Pilot.Seed != 2401 {
		t.Fatal("wrong pilot fixture")
	}
	for _, name := range files {
		hash, err := profile.FileSHA256(filepath.Join(root, "cmd/dbark/testdata/pilot", name))
		if err != nil || hash != doc.Pilot.Inputs[name] {
			t.Fatal("fixture differs from acceptance run", name, err)
		}
	}
}
