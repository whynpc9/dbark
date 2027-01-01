//go:build dm8

package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func pilotID(inv catalog.Inventory, kind, name string) string {
	return catalog.Key{Schema: "dbo", Name: name, Kind: kind}.ID(inv.Source)
}

// Only the fixture's two reviewed objects have test approvals.
func approvePilot(t *testing.T, m *migration, inv catalog.Inventory) {
	t.Helper()
	client := pilotID(inv, "table", "client24")
	bill := pilotID(inv, "table", "bill24")
	change := config.StructureApproval{ObjectID: client, Column: 1, Action: "reseed_identity", Approval: config.Approval{Ref: "PILOT-24"}}
	base := m.yaml
	configure := func(types []string) {
		t.Helper()
		policy, err := json.Marshal(map[string]any{"consistency": "immutable_source", "structure_approvals": []config.StructureApproval{change}, "type_approvals": types})
		if err != nil {
			t.Fatal(err)
		}
		m.yaml = base + "policy: " + string(policy) + "\n"
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	}
	configure([]string{})
	draft := m.generatorPlan(t, "review", 3)
	var hash string
	for _, o := range draft.Objects {
		switch o.StableID {
		case client:
			if o.Decision != plan.OverrideRequired || len(o.Changes) != 1 || o.Changes[0].Action != change.Action || o.Changes[0].Column != 1 || o.Changes[0].Approved {
				t.Fatal("unexpected identity plan", o.Reasons)
			}
			change.Hash = o.Changes[0].Hash
		case bill:
			if o.Decision != plan.OverrideRequired || !slices.Equal(o.Reasons, []string{"type_behavior_approval_required"}) {
				t.Fatal("unexpected type plan", o.Reasons)
			}
			var behavior []string
			for _, m := range o.Mappings {
				behavior = append(behavior, m.Behavior...)
			}
			if !slices.Equal(behavior, []string{"calendar_gap_1582_10_05_to_14", "utf16_units_to_characters"}) {
				t.Fatal("unreviewed changes", behavior)
			}
			hash = o.TypeApprovalHash
		default:
			if o.Decision != plan.Auto {
				t.Errorf("unexpected refusal %s %s %v", o.Name, o.Decision, o.Reasons)
			}
		}
	}
	if len(change.Hash) != 64 || len(hash) != 64 || t.Failed() {
		t.Fatal("missing pilot approvals")
	}
	configure([]string{hash})
	m.plan = m.generatorPlan(t, "approved", 0)
	if !m.plan.Executable || len(m.plan.Objects) != 12 || len(m.plan.Views()) != 3 || len(m.plan.Generators()) != 2 || len(m.plan.Tables()) != 4 {
		t.Fatal("unexpected approved scope")
	}
	for _, o := range m.plan.Objects {
		if o.Decision != plan.Auto || o.Schema != "dbo" {
			t.Fatal("unapproved object", o.Name, o.Decision)
		}
	}
}

func TestPilotSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make acceptance ROUTE=sqlserver-dm8")
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m, inv := pilotSource(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca, false)
	approvePilot(t, m, inv)
	m.db.SQL(t, `ALTER DATABASE dbark8 SET READ_ONLY WITH ROLLBACK IMMEDIATE`)
	proof, err := json.Marshal(capture.Freeze{
		FormatVersion: 1, Level: "immutable_source", Description: "NEVER_LOG freeze 24", ServerFingerprint: inv.Source.ServerFingerprint,
		Database: inv.Source.Database, FrozenAt: time.Now().UTC(), WritesStopped: true, Drained: true, SchemaFrozen: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	m.proof = string(proof)
	m.attest(t, "immutable_source")
	m.freezeGenerators(t)
	sealed := m.capture(t, "capture.json", 0)
	if sealed.Epoch.Audit == nil || sealed.Epoch.Evidence.FormatVersion != 2 || sealed.Archive == nil || sealed.Archive.Mode != "table_spool" || len(sealed.Views) != 3 {
		t.Fatal("incomplete source proof")
	}
	next := map[string]int64{pilotID(inv, "table", "client24"): 43, pilotID(inv, "sequence", "ticket24"): 704}
	for _, g := range sealed.Generators {
		if g.Next != next[g.ID] || g.Maximum == nil || *g.Maximum != g.Next-1 {
			t.Fatal("generator continuation")
		}
		delete(next, g.ID)
	}
	if len(next) != 0 {
		t.Fatal("missing generator")
	}
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 0, "verify", "--level", "full", "--run-dir", "run")
	var report verify.Report
	doc := readFile(t, m.file("run/verify.json"))
	m.safe(t, doc)
	if err := artifact.Decode([]byte(doc), &report); err != nil {
		t.Fatal(err)
	}
	var status load.Status
	if err := json.Unmarshal([]byte(m.cli(t, 0, "status", "--run-dir", "run")), &status); err != nil {
		t.Fatal(err)
	}
	if !report.ReadyForCutover || !status.ReadyForCutover || report.PlanHash != m.plan.PlanHash || report.CaptureHash != m.hash || report.RunID != status.RunID {
		t.Fatal("report and target do not agree", status.Status, status.Differences)
	}
	tables := map[string]int64{"client24": 2, "bill24": 3, "heap24": 5, "empty24": 0}
	views := map[string]int64{"lines24": 3, "totals24": 2, "echo24": 5}
	pilotCoverage(t, inv, sealed, report, status, tables, views)
	if report.Conclusion != "passed_with_approved_changes" || len(report.StructureChanges) != 1 ||
		!report.StructureChanges[0].Approved || report.StructureChanges[0].Action != "reseed_identity" {
		t.Fatal("unexpected approval disclosure")
	}
	// Only the known site-specific items covered by the pilot dispositions
	// may remain open. New unknowns require review before certifying a run.
	if !slices.Equal(report.EnvironmentUnverified, []string{
		"control_table_permission", "dedicated_namespace_permission", "freeze_owner", "freeze_window",
		"largest_row_bytes", "largest_table_bytes", "largest_value_bytes", "network_baseline",
		"source_tls_details", "staging_table_permission", "target_collation", "target_driver_redistribution",
		"target_free_disk", "target_log_capacity", "temporary_free_disk",
	}) || !slices.Equal(report.Pending, []string{"permissions", "functions_and_triggers", "application_sql_and_transactions", "manual_cutover_decision"}) {
		t.Fatal("review the site and cutover checklist")
	}
	dest.AssertSQL(t, readFile(t, pilotDir+"dm8-golden.sql"))
	handoff := pilotHandoff(t, m, dest, report)
	m.scanPilot(t)
	rec := measureClient(t, m, testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults"), "../../evidence/source/sqlserver/profile.json", "../../evidence/dm8/gateway/profile.json", inv, sealed, report)
	if rec.Source.Mode != fmt.Sprintf("compatibility_level=%d", inv.Discovery.Environment.Compatibility) {
		t.Fatal("source mode mismatch")
	}
	rec.Seed, rec.Tables, rec.Views = pilotSeed, tables, views
	rec.Unknown, rec.Handoff = len(status.Target.UnknownChunks), handoff
	rec.Changes = []string{"reseed_identity", "calendar_gap_1582_10_05_to_14", "utf16_units_to_characters"}
	rec.Inputs = map[string]string{}
	for _, f := range []string{"sqlserver.sql", "sqlserver-objects.json", "sqlserver-golden.sql", "dm8-golden.sql"} {
		rec.Inputs[f] = pilotHash(t, pilotDir+f)
	}
	m.recordPilot(t, rec)
}

// Only the synthetic DBA performs the handoff. Verify two application
// transactions on either side of the rejected attempts to reuse the run.
func pilotHandoff(t *testing.T, m *migration, dest testkit.DM8, r verify.Report) string {
	t.Helper()
	state := openDMWrites(t, m, dest, r)
	dest.Admin(t, `INSERT INTO DBARK_PROBE."client24"("tenant","code") VALUES(9,1);
INSERT INTO DBARK_PROBE."bill24"("tenant","code","units","price") VALUES(9,1,3,10);
COMMIT;`)
	for _, command := range []string{"resume", "cleanup", "verify"} {
		m.cli(t, 7, command, "--run-dir", "run")
	}
	dest.Admin(t, `INSERT INTO DBARK_PROBE."client24"("tenant","code") VALUES(10,1);
INSERT INTO DBARK_PROBE."bill24"("tenant","code","units","price") VALUES(10,1,2,17);
COMMIT;`)
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."lines24" WHERE "id"=704 AND "client_id"=43 AND "extended"=30)
AND EXISTS (SELECT 1 FROM DBARK_PROBE."lines24" WHERE "id"=705 AND "client_id"=44 AND "extended"=34)
AND EXISTS (SELECT 1 FROM DBARK_PROBE.MIGRATION_JOBS WHERE JOB_STATE='WRITES_OPEN')`)
	return state
}

func openDMWrites(t *testing.T, m *migration, dest testkit.DM8, r verify.Report) string {
	t.Helper()
	run, err := load.Read(m.file("run"))
	if err != nil || run.IdentityHash != r.IdentityHash || run.RunID != r.RunID || run.Status != r.Status || !run.ReadyForCutover {
		t.Fatal("run differs from verification evidence", err)
	}
	dest.Admin(t, `UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='WRITES_OPEN'
WHERE JOB_STATE='READY_FOR_CUTOVER' AND NAMESPACE_KEY='`+run.NamespaceKey+`' AND OWNER_RUN_ID='`+run.RunID+`'
  AND PLAN_HASH='`+r.PlanHash+`' AND CAPTURE_HASH='`+r.CaptureHash+`';
COMMIT;`)
	var handoff load.Status
	if json.Unmarshal([]byte(m.cli(t, 0, "status", "--run-dir", "run")), &handoff) != nil || handoff.Status != "WRITES_OPEN" || handoff.ReadyForCutover || handoff.RunID != r.RunID {
		t.Fatal("handoff not visible")
	}
	return handoff.Status
}
