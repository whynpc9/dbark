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
func published(t *testing.T, r route, seed int, files ...string) pilot.Record {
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
	if len(files) == 0 {
		files = []string{r.Source + ".sql", r.Source + "-objects.json", r.Source + "-golden.sql", r.Target + "-golden.sql"}
	}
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
	checkProfiles(t, p, "targets/kingbasees")
}

func checkProfiles(t *testing.T, p pilot.Record, target string) {
	t.Helper()
	for path, endpoint := range map[string]pilot.Endpoint{"source/" + p.Source.Adapter: p.Source, target: p.Target} {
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

func TestPublishedCrossRoutes(t *testing.T) {
	for _, tc := range []struct {
		r                         route
		target, mapping, encoding string
		inventory, canonical      int
		changes                   []string
	}{
		{sqlServerKingbase(), "targets/kingbasees", "sqlserver_kingbasees_v1", "dbark-canonical-v2", 5, 2,
			[]string{"accept_nulls", "binary_width_to_bytea", "microsecond_precision", "no_embedded_nul", "utf16_units_to_characters"}},
		{postgresDM8(), "dm8/gateway", "postgresql_dm8_v1", "dbark-canonical-v3", 7, 3,
			[]string{"accept_nulls", "finite_calendar_years_1_to_9999_except_1582_gap", "inline_row_budget", "numeric_nan_not_supported", "unbounded_bytea_to_varbinary_7800", "unbounded_text_to_varchar_2000", "utc_instant_fixed_offset_zero", "virtualize"}},
		{sqlServerOceanBase(), "targets/oceanbase_mysql", "sqlserver_oceanbase_mysql_v1", "dbark-canonical-v2", 5, 2,
			[]string{"accept_nulls", "finite_common_civil_range", "microsecond_precision", "utf16_units_to_characters", "utf8mb4_binary_collation", "validate"}},
		{postgresOceanBase(), "targets/oceanbase_mysql", "postgresql_oceanbase_mysql_v1", "dbark-canonical-v3", 7, 3,
			[]string{"accept_nulls", "finite_common_civil_range", "no_numeric_nan_or_infinity", "utc_instant_as_datetime", "utf8mb4_binary_collation_pad_space", "validate"}},
	} {
		name := tc.r.Source + "-" + tc.r.Target
		t.Run(name, func(t *testing.T) {
			seed, version, unverified, view := 29, 13, 15, "totals29"
			if tc.r.Target == "oceanbase_mysql" {
				seed, version, unverified, view = 30, 14, 14, "recent30"
			}
			p := published(t, tc.r, seed, name+".sql", name+"-objects.json", name+"-source.sql", name+"-target.sql")
			checkProfiles(t, p, tc.target)
			if p.Mapping != tc.mapping || p.Encoding != tc.encoding || !maps.Equal(p.Protocols, map[string]int{
				"cli": 1, "config": 1, "inventory": tc.inventory, "plan": version, "capture": 6, "canonical": tc.canonical, "package": 1, "run": 1, "recovery": 3, "verify": 8,
			}) {
				t.Fatal("wrong protocol or mapping")
			}
			if p.Observed != 13 || p.Approved != 13 || p.Outside != 0 ||
				!maps.Equal(p.Tables, map[string]int64{"account29": 2, "bill29": 3, "heap29": 5, "empty29": 0}) ||
				!maps.Equal(p.Views, map[string]int64{"lines29": 3, view: 2, "echo29": 5}) {
				t.Fatal("scope or row counts differ from the native fixtures")
			}
			if p.Conclusion != "passed_with_approved_changes" || !slices.Equal(p.Changes, tc.changes) ||
				p.Evidence != "frozen_writes" || !slices.Contains(p.Pending, "source_unchanged_not_guaranteed_without_independent_audit") ||
				len(p.Unverified) != unverified || len(p.Pending) != 5 {
				t.Fatal("missing approved change or site checks", p.Changes)
			}
		})
	}
}
