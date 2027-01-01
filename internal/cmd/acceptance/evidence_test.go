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
func published(t *testing.T, r route, seed int) pilot.Record {
	t.Helper()
	const root = "../../.."
	if err := r.validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "evidence/pilot", r.Source+"-"+r.Target, "acceptance.json"))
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
	if artifact.Decode(raw, &doc) != nil || doc.Scope != "restricted_pilot" ||
		doc.Route != r.Source+"-"+r.Target || doc.Started.IsZero() || !doc.Finished.After(doc.Started) ||
		doc.Started.Location() != time.UTC || doc.Finished.Location() != time.UTC {
		t.Fatal("invalid acceptance envelope")
	}
	if err := doc.Pilot.Validate(r.Source, r.Target); err != nil {
		t.Fatal(err)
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
	files := []string{r.Source + ".sql", r.Source + "-objects.json", r.Source + "-golden.sql", r.Target + "-golden.sql"}
	if len(doc.Pilot.Inputs) != len(files) || doc.Pilot.Seed != seed {
		t.Fatal("wrong pilot fixture")
	}
	for _, name := range files {
		hash, err := profile.FileSHA256(filepath.Join(root, "cmd/dbark/testdata/pilot", name))
		if err != nil || hash != doc.Pilot.Inputs[name] {
			t.Fatal("fixture differs from acceptance run", name, err)
		}
	}
	return doc.Pilot
}

func TestPublishedSQLServerDM8(t *testing.T) {
	p := published(t, sqlServerDM8(), 2401)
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
}

func TestPublishedPostgresKingbase(t *testing.T) {
	p := published(t, postgresKingbase(), 2801)
	if p.Evidence != "frozen_writes" || p.Observed != 24 || p.Approved != 14 || p.Outside != 10 ||
		!maps.Equal(p.Tables, map[string]int64{"account28": 2, "bill28": 3, "heap28": 5, "empty28": 0}) ||
		!maps.Equal(p.Views, map[string]int64{"lines28": 3, "totals28": 2, "echo28": 5}) {
		t.Fatal("scope or row counts differ from the PostgreSQL goldens")
	}
	if p.Conclusion != "passed_with_approved_changes" || !slices.Equal(p.Changes, []string{"accept_nulls"}) ||
		len(p.Unverified) != 15 || len(p.Pending) != 5 || !slices.Contains(p.Pending, "source_unchanged_not_guaranteed_without_independent_audit") {
		t.Fatal("missing approved change or site checks")
	}
	if p.Mapping != "postgresql_kingbasees_structure_v3" || p.Encoding != "dbark-canonical-v3" ||
		!maps.Equal(p.Protocols, map[string]int{
			"cli": 1, "config": 1, "inventory": 7, "plan": 12, "capture": 6, "canonical": 3,
			"package": 1, "run": 1, "recovery": 3, "verify": 8,
		}) {
		t.Fatal("incorrect PostgreSQL protocol binding")
	}
	for path, endpoint := range map[string]pilot.Endpoint{"source/postgresql": p.Source, "targets/kingbasees": p.Target} {
		r, err := profile.Read(filepath.Join("../../..", "evidence", path, "profile.json"))
		if err != nil {
			t.Fatal(err)
		}
		e := r.Profile.Environment
		if endpoint.ProfileID != r.Profile.ID || e.Adapter != endpoint.Adapter || e.Driver != endpoint.Driver ||
			e.Mode != endpoint.Mode || e.ProductVersion != endpoint.Version || e.Toolchain != p.Client.GoVersion ||
			e.OS != p.Client.OS || e.Arch != p.Client.Arch || e.CGO != p.Client.CGO {
			t.Fatal("published result does not match adapter probe", path)
		}
	}
}
