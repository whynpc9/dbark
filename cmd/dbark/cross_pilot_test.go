//go:build dm8 || kingbasees || oceanbase

package main_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func crossSeed(route string) int {
	if strings.HasSuffix(route, "-oceanbase_mysql") {
		return 30
	}
	return 29
}

func crossSource(t *testing.T, kind, route string) testkit.Database {
	t.Helper()
	db := testkit.StartDatabase(t, kind)
	db.SQL(t, strings.ReplaceAll(readFile(t, pilotDir+route+".sql"), "{{seed}}", strconv.Itoa(crossSeed(route))))
	return db
}

// Each pilot has its own operator checklist, source script, native value
// oracles, target driver, artifacts and application handoff.
func (f crossFixture) pilot(t *testing.T, requests []config.StructureApproval, native func(*testing.T, string), handoff func(*testing.T, *migration, verify.Report) string) {
	t.Helper()
	m := f.migration(t)
	route := f.db.Kind + "-" + f.target
	var keys []catalog.Key
	if json.Unmarshal([]byte(readFile(t, pilotDir+route+"-objects.json")), &keys) != nil || len(keys) != 13 || catalog.NormalizeKeys(keys) != nil {
		t.Fatal("invalid checklist")
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		t.Fatal(err)
	}
	m.yaml = strings.Replace(m.yaml, "target:", "  expected_objects: "+string(raw)+"\ntarget:", 1)
	m.yaml = strings.Replace(m.yaml, "level: full", "level: full, views: result_validated", 1)
	inv := m.crossInspect(t)
	if !slices.Equal(inv.Discovery.Expected, keys) || !slices.Equal(inv.Discovery.Database, keys) {
		t.Fatal("operator checklist mismatch")
	}
	for i := range requests {
		req := &requests[i]
		req.Ref = "CROSS-29"
		switch req.Action {
		case "accept_nulls":
			req.ObjectID = catalog.Key{Schema: f.schema, Kind: "unique_constraint", Parent: "account29", Name: "external29"}.ID(inv.Source)
		case "validate":
			req.ObjectID = catalog.Key{Schema: f.schema, Kind: "check_constraint", Parent: "bill29", Name: "valid29"}.ID(inv.Source)
		case "virtualize":
			req.ObjectID = catalog.Key{Schema: f.schema, Kind: "table", Name: "bill29"}.ID(inv.Source)
		default:
			t.Fatal("unreviewed action")
		}
	}
	m.crossApprove(t, inv, requests...)
	sealed := m.capture(t, "capture.json", 0)
	if sealed.Archive == nil || sealed.Archive.Mode != "table_spool" {
		t.Fatal("incorrect spool proof")
	}
	if f.target == "oceanbase_mysql" {
		if len(sealed.Generators) != 0 {
			t.Fatal("unexpected generator")
		}
	} else if len(sealed.Generators) != 1 || sealed.Generators[0].Maximum == nil || *sealed.Generators[0].Maximum != 703 || sealed.Generators[0].Next != 704 {
		t.Fatal("incorrect generator proof")
	}
	m.cli(t, 0, m.applyArgs("run")...)
	m.planForResume(t)
	m.cli(t, 2, "verify", "--level", "sampled", "--run-dir", "run")
	if m.status(t).Status != "DATA_LOADED" {
		t.Fatal("incorrect verification level crossed barrier")
	}
	m.cli(t, 0, "verify", "--level", "full", "--run-dir", "run")
	var r verify.Report
	if err := artifact.Decode([]byte(readFile(t, m.file("run/verify.json"))), &r); err != nil || r.PlanHash != m.plan.PlanHash || r.CaptureHash != m.hash {
		t.Fatal("verification binding", err)
	}
	status := m.liveStatus(t)
	tables := map[string]int64{"account29": 2, "bill29": 3, "heap29": 5, "empty29": 0}
	views := map[string]int64{"lines29": 3, "totals29": 2, "echo29": 5}
	if f.target == "oceanbase_mysql" {
		delete(views, "totals29")
		views["recent30"] = 2
	}
	pilotCoverage(t, inv, sealed, r, status, tables, views)
	if !r.ReadyForCutover || !status.ReadyForCutover || r.RunID != status.RunID || r.Conclusion != "passed_with_approved_changes" || len(r.StructureChanges) != len(requests) || !slices.Contains(r.Pending, "source_unchanged_not_guaranteed_without_independent_audit") {
		t.Fatal("missing disclosure or proof")
	}
	var changes []string
	for _, req := range requests {
		if !slices.ContainsFunc(r.StructureChanges, func(c plan.StructureChange) bool { return c.Approved && c.Hash == req.Hash && c.Action == req.Action }) {
			t.Fatal("missing approval", req.Action)
		}
		changes = append(changes, req.Action)
	}
	for _, o := range m.plan.Tables() {
		for _, col := range o.Mappings {
			if len(col.Behavior) > 0 && !slices.Contains(m.plan.Policy.TypeApprovals, o.TypeApprovalHash) {
				t.Fatal("missing type approval")
			}
			changes = append(changes, col.Behavior...)
		}
	}
	slices.Sort(changes)
	native(t, route)
	state := handoff(t, m, r)
	m.scanPilot(t)
	rec := measureClient(t, m, testkit.BuildTagged(t, "dbark", targetTag(f.target)+",dbarkfaults"), "../../evidence/source/"+f.db.Kind+"/profile.json", "../../evidence/"+f.profile+"/profile.json", inv, sealed, r)
	rec.Seed, rec.Tables, rec.Views = crossSeed(route), tables, views
	rec.Unknown, rec.Handoff = len(status.Target.UnknownChunks), state
	rec.Changes = slices.Compact(changes)
	rec.Inputs = map[string]string{}
	for _, suffix := range []string{".sql", "-objects.json", "-source.sql", "-target.sql"} {
		rec.Inputs[route+suffix] = pilotHash(t, pilotDir+route+suffix)
	}
	m.recordPilot(t, rec)
}
