//go:build kingbasees

package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func TestPilotPostgresKingbase(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("run make acceptance ROUTE=postgresql-kingbasees")
	}
	db := pgPilotDB(t)
	d := testkit.StartSQLTarget(t, "kingbasees")
	bin := testkit.BuildTagged(t, "dbark", "kingbasees")
	m, inv := pgPilotPlan(t, db, bin, d.URL(), d.CAFile, "src")
	id := catalog.Key{Schema: "src", Kind: "unique_constraint", Parent: "account28", Name: "external28"}.ID(inv.Source)
	req := config.StructureApproval{ObjectID: id, Action: "accept_nulls", Approval: config.Approval{Ref: "PILOT-28"}}
	base := m.yaml
	for step, name := range []string{"review", "approved"} {
		reqJSON, err := json.Marshal([]config.StructureApproval{req})
		if err != nil {
			t.Fatal(err)
		}
		m.yaml = base + "policy: {structure_approvals: " + string(reqJSON) + "}\n"
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
		code := 3
		if step == 1 {
			code = 0
		}
		p := m.pgPlan(t, name, code)
		for _, o := range p.Objects {
			want := plan.Auto
			if step == 0 && (o.StableID == id || o.Name == "account28") {
				want = plan.OverrideRequired
			}
			if o.Decision != want {
				t.Errorf("unexpected decision for %s %s %v", o.Name, o.Decision, o.Reasons)
			}
			if o.StableID != id {
				if len(o.Changes) > 0 {
					t.Errorf("unreviewed changes for %s", o.Name)
				}
				continue
			}
			if len(o.Changes) != 1 || o.Changes[0].Action != req.Action || o.Changes[0].Approved != (step == 1) || len(o.Changes[0].Hash) != 64 {
				t.Fatal("unreviewed change to unique constraint", o.Decision, o.Changes)
			}
			req.Hash = o.Changes[0].Hash
		}
		if len(p.Objects) != 14 || req.Hash == "" || t.Failed() {
			t.Fatal("unexpected pilot scope", p.Blockers)
		}
		m.plan = p
	}
	// The isolated source has no application writers. This extra default
	// is a guard against mistakes, not independent evidence of immutability.
	db.SQL(t, "ALTER DATABASE postgres SET default_transaction_read_only=on;")
	m.pgPilotFreeze(t, inv)
	sealed := m.capture(t, "capture.json", 0)
	if sealed.Archive == nil || sealed.Archive.Mode != "table_spool" || sealed.Encoding != "postgresql_structure_v3" ||
		len(sealed.Generators) != 1 || sealed.Generators[0].Maximum == nil || *sealed.Generators[0].Maximum != 707 || sealed.Generators[0].Next != 713 ||
		len(sealed.Epoch.Positions) != 1 || !sealed.Epoch.Positions[0].Called || sealed.Epoch.Evidence.Level != "frozen_writes" {
		t.Fatal("incorrect source or sequence proof")
	}
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 2, "verify", "--level", "sampled", "--run-dir", "run")
	if s := m.status(t); s.Status != "DATA_LOADED" {
		t.Fatal("sample became full")
	}
	m.cli(t, 0, "verify", "--level", "full", "--run-dir", "run")
	var r verify.Report
	if err := artifact.Decode([]byte(readFile(t, m.file("run/verify.json"))), &r); err != nil {
		t.Fatal(err)
	}
	status := m.kbStatus(t)
	if !r.ReadyForCutover || !status.ReadyForCutover || r.PlanHash != m.plan.PlanHash || r.CaptureHash != m.hash || r.RunID != status.RunID {
		t.Fatal("approval, load and verification disagree")
	}
	tables := map[string]int64{"account28": 2, "bill28": 3, "heap28": 5, "empty28": 0}
	views := map[string]int64{"lines28": 3, "totals28": 2, "echo28": 5}
	pilotCoverage(t, inv, sealed, r, status, tables, views)
	if r.Conclusion != "passed_with_approved_changes" || len(r.StructureChanges) != 1 || r.StructureChanges[0].Hash != req.Hash || !r.StructureChanges[0].Approved || r.StructureChanges[0].Action != req.Action {
		t.Fatal("missing NULL uniqueness disclosure")
	}
	if !slices.Equal(r.EnvironmentUnverified, []string{"control_table_permission", "dedicated_namespace_permission", "freeze_owner", "freeze_window",
		"largest_row_bytes", "largest_table_bytes", "largest_value_bytes", "network_baseline", "source_tls_details", "staging_table_permission",
		"target_collation", "target_driver_redistribution", "target_free_disk", "target_log_capacity", "temporary_free_disk"}) ||
		!slices.Equal(r.Pending, []string{"permissions", "functions_and_triggers", "application_sql_and_transactions", "manual_cutover_decision", "source_unchanged_not_guaranteed_without_independent_audit"}) {
		t.Fatal("site checklist changed", r.EnvironmentUnverified, r.Pending)
	}
	if db.SQL(t, readFile(t, pilotDir+"postgresql-golden.sql")) != "t" || kbSQL(t, d, readFile(t, pilotDir+"kingbasees-golden.sql")) != "t" {
		t.Fatal("native post-load golden query failed")
	}
	handoff := m.kbHandoff(t, d, r)
	m.scanPilot(t)
	rec := measureClient(t, m, testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults"), "../../evidence/source/postgresql/profile.json", "../../evidence/targets/kingbasees/profile.json", inv, sealed, r)
	if rec.Source.Mode != "postgresql" || rec.Target.Mode != "pg" {
		t.Fatal("wrong pilot database mode")
	}
	rec.Seed, rec.Tables, rec.Views = pgPilotSeed, tables, views
	rec.Unknown, rec.Handoff = len(status.Target.UnknownChunks), handoff
	rec.Changes = []string{req.Action}
	rec.Inputs = map[string]string{}
	for _, f := range []string{"postgresql.sql", "postgresql-objects.json", "postgresql-golden.sql", "kingbasees-golden.sql"} {
		rec.Inputs[f] = pilotHash(t, pilotDir+f)
	}
	m.recordPilot(t, rec)
}

func (m migration) kbHandoff(t *testing.T, d testkit.SQLTarget, r verify.Report) string {
	t.Helper()
	state := m.openKBWrites(t, d, r)
	// In a single session the sequence cache still has 716,719 and 722.
	// The next independent application connection will reserve another range.
	for i, want := range []string{"713|33", "725|33"} {
		if i == 1 {
			m.cli(t, 7, "resume", "--run-dir", "run")
			m.cli(t, 7, "verify", "--run-dir", "run")
			m.cli(t, 3, "cleanup", "--run-dir", "run")
		}
		insert := `INSERT INTO dbark_probe.bill28 (tenant,acct,units) VALUES (7,1,3) RETURNING id,extended;`
		if got := kbSQL(t, d, insert); strings.TrimSpace(got) != want {
			t.Fatal("future application insert", i, got)
		}
	}
	if kbSQL(t, d, `SELECT count(*) FROM dbark_probe.bill28;
SELECT job_state FROM dbark_probe."MIGRATION_JOBS";`) != "5\nWRITES_OPEN" {
		t.Fatal("old run changed application data or ownership")
	}
	return state
}

func (m migration) openKBWrites(t *testing.T, d testkit.SQLTarget, r verify.Report) string {
	t.Helper()
	b, err := load.ReadBinding(m.file("run"))
	if err != nil || b.IdentityHash != r.IdentityHash || b.RunID != r.RunID || b.PlanHash != r.PlanHash || b.CaptureHash != r.CaptureHash {
		t.Fatal("handoff binding mismatch")
	}
	got := kbSQL(t, d, fmt.Sprintf(`UPDATE dbark_probe."MIGRATION_JOBS" SET job_state='WRITES_OPEN'
 WHERE job_state='READY_FOR_CUTOVER' AND run_id='%s' AND identity_hash='%s' AND catalog_hash='%s'
 RETURNING job_state;`, b.RunID, b.IdentityHash, b.ControlHash))
	s := m.status(t)
	if got != "WRITES_OPEN" || s.Status != got || s.RunID != r.RunID {
		t.Fatal("unconfirmed handoff")
	}
	return s.Status
}
