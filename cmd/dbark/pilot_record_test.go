package main_test

import (
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/testkit/pilot"
	"github.com/whynpc9/dbark/internal/verify"
)

// Check counts against independently specified fixture labels. Never derive
// them from either the receipts or the result of the migration itself.
func pilotCoverage(t *testing.T, inv catalog.Inventory, sealed capture.Manifest, r verify.Report, status load.Status, tables, views map[string]int64) {
	t.Helper()
	var expected, approved, outside []string
	names := map[string]string{}
	for _, key := range inv.Discovery.Expected {
		id := key.ID(inv.Source)
		expected = append(expected, id)
		if slices.Contains(inv.Source.Schemas, key.Schema) {
			approved = append(approved, id)
			names[id] = key.Name
		} else {
			outside = append(outside, id)
		}
	}
	slices.Sort(expected)
	slices.Sort(approved)
	slices.Sort(outside)
	if r.ScopeReport == nil || !r.ScopeComplete || r.Scope.Basis != "operator_checklist" ||
		!slices.Equal(r.Scope.Expected, expected) || !slices.Equal(r.Scope.Observed, expected) ||
		!slices.Equal(r.Scope.Approved, approved) || !slices.Equal(r.Scope.Outside, outside) ||
		len(r.Excluded)+len(r.Exclusions)+len(r.Unverified)+len(r.ApprovedLosses)+len(r.LossReport) != 0 {
		t.Fatal("scope or loss disclosure differs from the fixture")
	}
	n := len(tables)
	if r.Level != "full" || r.Mode != "sorted_row_digest_multiset" || r.SourceProof != "independent_scan" ||
		r.EvidenceLevel != sealed.Epoch.Evidence.Level || r.Constraints != "validated" ||
		r.Coverage != (verify.Coverage{Approved: n, Scanned: n, Matched: n, ExactTargetScope: true}) ||
		len(r.Tables) != n || len(sealed.Tables) != n {
		t.Fatal("incomplete full scan")
	}
	seen := map[string]bool{}
	var total int64
	for i, table := range r.Tables {
		name := names[table.ID]
		want, ok := tables[name]
		shape := table.TargetShape
		if !ok || seen[name] || table.ID != sealed.Tables[i].ID || sealed.Tables[i].Rows != want || !table.CaptureMatched ||
			!shape.Matches || !shape.Constraints || !shape.Receipts || shape.PhysicalID <= 0 ||
			table.Source == nil || table.Target == nil || table.Source.ExactCount != want || table.Source.Scanned != want ||
			len(table.Source.Digest) != 64 || *table.Source != *table.Target || table.Sample != nil ||
			len(table.Problems)+len(table.Differences) != 0 {
			t.Fatal("table proof disagrees with fixture", name)
		}
		for _, member := range shape.Members {
			if !member.Validated {
				t.Fatal("unvalidated member", name, member.Kind)
			}
		}
		seen[name] = true
		total += want
	}
	if status.Target.LoadedRows != total || status.Target.Status != "READY_FOR_CUTOVER" || status.Cache == nil ||
		len(status.Differences)+len(status.Target.UnknownChunks)+len(status.Cache.UnknownChunks) != 0 {
		t.Fatal("unreconciled load")
	}
	if r.Views.Compiled != "passed" || r.Views.ResultValidated != "passed" || len(r.Views.Objects) != len(views) || len(sealed.Views) != len(views) {
		t.Fatal("incomplete view proof")
	}
	for i, v := range r.Views.Objects {
		name := names[v.ID]
		want, ok := views[name]
		if !ok || seen[name] || v.ID != sealed.Views[i].ID || sealed.Views[i].Rows != want ||
			v.Requested != "result_validated" || v.Grade != v.Requested || v.Problem != "" ||
			v.SourceRows == nil || v.TargetRows == nil || *v.SourceRows != want || *v.TargetRows != want {
			t.Fatal("view proof disagrees with fixture", name)
		}
		seen[name] = true
	}
	identity := "validated"
	if !slices.ContainsFunc(r.Generators, func(g verify.Generator) bool { return g.Kind == "identity" }) {
		identity = "not_applicable"
	}
	sequence := "validated"
	if len(sealed.Generators) == 0 {
		sequence = "not_applicable"
	}
	if r.Identities != identity || r.Sequences != sequence || len(r.Generators) != len(sealed.Generators) {
		t.Fatal("generator verification incomplete")
	}
	for i, g := range r.Generators {
		if g.ObjectID != sealed.Generators[i].ID || !g.StepConfirmed || !g.StructureMatches || !g.ContinuationMatches ||
			!g.HighWaterMatches || g.PhysicalID <= 0 || g.TrialValues != 0 {
			t.Fatal("generator proof failed")
		}
	}
}

// Check all fixture outputs, including the retained encrypted spool. Only
// operator inputs are allowed to contain their own secret evidence.
func (m migration) scanPilot(t *testing.T) {
	t.Helper()
	err := fs.WalkDir(os.DirFS(m.dir), ".", func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		switch path {
		case "migration.yaml", "freeze.json", "audit.json":
			return nil
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("unexpected output type")
		}
		m.safe(t, readFile(t, m.file(path)))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func pilotHash(t *testing.T, path string) string {
	t.Helper()
	sum, err := profile.FileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func measureClient(t *testing.T, m *migration, faults testkit.Binary, sourceProfile, targetProfile string, inv catalog.Inventory, sealed capture.Manifest, r verify.Report) pilot.Record {
	t.Helper()
	var v struct {
		Build     pilot.Client   `json:"build"`
		Protocols map[string]int `json:"protocols"`
	}
	if json.Unmarshal([]byte(m.cli(t, 0, "version", "--verbose")), &v) != nil || v.Protocols == nil {
		t.Fatal("missing version report")
	}
	// Publish the protocols of the selected route, not the default adapter.
	for _, key := range []string{"inventory", "plan", "canonical"} {
		if inv.Source.Kind == "postgresql" {
			v.Protocols[key] = v.Protocols["postgresql_"+key]
		}
		delete(v.Protocols, "postgresql_"+key)
	}
	for _, name := range []string{"cross_plan", "oceanbase_plan"} {
		if m.plan.FormatVersion == v.Protocols[name] {
			v.Protocols["plan"] = v.Protocols[name]
		}
		delete(v.Protocols, name)
	}
	if v.Protocols["inventory"] != inv.FormatVersion || r.Encoding != "dbark-canonical-v"+strconv.Itoa(v.Protocols["canonical"]) ||
		v.Protocols["plan"] != m.plan.FormatVersion || v.Protocols["capture"] != sealed.FormatVersion || v.Protocols["verify"] != r.FormatVersion {
		t.Fatal("protocols differ from issued artifacts")
	}
	info, err := buildinfo.ReadFile(string(m.bin))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range info.Settings {
		if s.Key == "CGO_ENABLED" {
			v.Build.CGO = s.Value
		}
	}
	v.Build.Binary = pilotHash(t, string(m.bin))
	v.Build.Faults = pilotHash(t, string(faults))
	endpoint := func(path, role string) pilot.Endpoint {
		t.Helper()
		rep, err := profile.Read(path)
		p := rep.Profile
		e := p.Environment
		if err != nil || rep.Evidence.ExecutableSHA256 == "" || e.Role != role || !e.Driver.Linked(info) ||
			e.OS != v.Build.OS || e.Arch != v.Build.Arch || e.CGO != v.Build.CGO || e.Toolchain != v.Build.GoVersion {
			t.Fatal("missing or mismatched profile", role)
		}
		return pilot.Endpoint{Adapter: e.Adapter, Version: e.ProductVersion, Mode: e.Mode, Driver: e.Driver, ProfileID: p.ID}
	}
	src, dst := endpoint(sourceProfile, "source"), endpoint(targetProfile, "target")
	env := inv.Discovery.Environment
	// The PG source probe reports server_version_num. Discovery also
	// preserves server_version, which includes a distribution suffix.
	version := inv.Source.ProductVersion
	if inv.Source.Kind == "postgresql" {
		version = strconv.Itoa(env.Compatibility)
	}
	if src.Version != version || env.Driver == nil || *env.Driver != src.Driver ||
		sealed.Epoch.DriverSHA256 != src.Driver.SHA256 || dst.ProfileID != m.plan.Target.ProfileID || env.ClientPlatform != v.Build.OS+"/"+v.Build.Arch {
		t.Fatal("pilot environment does not match profile")
	}
	return pilot.Record{Source: src, Target: dst, Client: v.Build, Protocols: v.Protocols,
		Encoding: r.Encoding, Mapping: r.Mapping, Inventory: inv.InventoryHash, Plan: r.PlanHash, Capture: r.CaptureHash,
		Verification: pilotHash(t, m.file("run/verify.json")), Evidence: r.EvidenceLevel, Proof: r.SourceProof, Mode: r.Mode,
		Observed: len(r.Scope.Observed), Approved: len(r.Scope.Approved), Outside: len(r.Scope.Outside), Constraints: r.Constraints,
		Identity: r.Identities, Sequence: r.Sequences, Conclusion: r.Conclusion, Ready: r.ReadyForCutover,
		Unverified: r.EnvironmentUnverified, Pending: r.Pending}
}

// The acceptance runner allocates a fresh private directory for this run.
// Regular integration tests still check the proof without publishing it.
func (m migration) recordPilot(t *testing.T, rec pilot.Record) {
	t.Helper()
	if err := rec.Validate(m.plan.Source.Kind, m.plan.Target.Kind); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	m.safe(t, string(raw))
	if path := os.Getenv("DBARK_PILOT_RECORD"); path != "" {
		f, err := os.OpenFile(filepath.Clean(path), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Write(raw)
		if closeErr := f.Close(); err != nil || closeErr != nil {
			t.Fatal("record write failed")
		}
	}
}
