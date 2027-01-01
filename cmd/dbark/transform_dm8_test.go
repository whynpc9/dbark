//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func TestTransformSQLServerDM8PriorRun(t *testing.T) {
	root := os.Getenv("DBARK_V2_ROOT")
	if root == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_V2_ROOT to an extracted v2 build")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m := prepareWithMapping(t, testkit.Binary(filepath.Join(root, "bin/dbark")), dsn, ca, false)
	profile, err := filepath.Abs("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, profile, filepath.Join(root, "evidence/dm8/gateway/profile.json"), 1)
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	m.approve(t)
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	before := m.verify(t, 0)
	m.bin = testkit.BuildTagged(t, "dbark", "dm8")
	m.cli(t, 0, "status", "--run-dir", "run")
	after := m.verify(t, 0)
	if m.plan.FormatVersion != plan.CoreVersion || before.FormatVersion != 1 || after.FormatVersion != verify.FormatVersion ||
		before.IdentityHash != after.IdentityHash || before.Mapping != after.Mapping || before.Encoding != after.Encoding ||
		len(after.LossReport) != 0 || after.Conclusion != "passed" || len(before.Tables) != len(after.Tables) {
		t.Fatal("v2 run changed during upgrade")
	}
	for i, table := range m.details(t, "run").Tables {
		if table.SchemaHash != before.Tables[i].SchemaHash || *table.Source != *before.Tables[i].Source || *table.Target != *before.Tables[i].Target {
			t.Fatal("v2 content contract changed")
		}
	}
}

func TestTransformSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-transform")
	}
	t.Run("drift_breaks_freeze", func(t *testing.T) { runTransform(t, "", true) })
	t.Run("recover_approved_projection", func(t *testing.T) { runTransform(t, "", false) })
}

func TestScopeSQLServerDM8PriorRun(t *testing.T) {
	prev := os.Getenv("DBARK_V3_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_V3_ROOT to an extracted v3 build")
	}
	dir, err := filepath.Abs(prev)
	if err != nil {
		t.Fatal(err)
	}
	runTransform(t, dir, true)
}

func runTransform(t *testing.T, prior string, injectDrift bool) {
	t.Helper()
	dest := testkit.StartDM8(t)
	dsn, root := dest.Gateway(t)
	current := testkit.BuildTagged(t, "dbark", "dm8")
	bin := current
	if prior != "" {
		bin = testkit.Binary(filepath.Join(prior, "bin/dbark"))
	}
	m := prepareWithMapping(t, bin, dsn, root, prior == "")
	if prior != "" {
		profile, err := filepath.Abs("../../evidence/dm8/gateway/profile.json")
		if err != nil {
			t.Fatal(err)
		}
		m.yaml = strings.Replace(m.yaml, profile, filepath.Join(prior, "evidence/dm8/gateway/profile.json"), 1)
	}
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.loss12 (id int PRIMARY KEY, tm time(7), z datetimeoffset(7), untouched time(7), already_exact time(7))
INSERT dbo.loss12 VALUES
 (1,'23:59:59.9999999','2024-02-29T23:30:00.1234567-14:00','00:00:01.0000010','00:00:01.0000010'),
 (2,'12:34:56.1234560','2024-03-01T12:30:00.0000000+00:00',NULL,NULL),
 (3,NULL,NULL,NULL,NULL),
 (4,'00:00:00.0000001','2024-03-01T00:01:00.0000001+05:45',NULL,NULL)`)
	m.dir = t.TempDir()
	// Keep the drift in a single active transaction. A concurrently
	// cancelled worker can legitimately require UNKNOWN reconciliation.
	m.yaml = strings.Replace(m.yaml, "workers: 2, batch_rows: 2", "workers: 1, batch_rows: 1", 1)
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	m.approve(t)
	// Even a structurally approved table must reject precision loss.
	m.capture(t, "rejected.json", 3)
	if err := os.Rename(m.file("approved"), m.file("exact")); err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(m.plan.Objects, func(e plan.Entry) bool { return e.Name == "loss12" })
	if index < 0 {
		t.Fatal("fixture missing")
	}
	id := m.plan.Objects[index].StableID
	requests := []config.Transformation{
		{TableID: id, Column: 2, Rule: plan.TruncateMicros, ApprovalRef: "CHG-12-1"},
		{TableID: id, Column: 3, Rule: plan.OffsetToUTC, ApprovalRef: "CHG-12-2"},
		{TableID: id, Column: 5, Rule: plan.TruncateMicros, ApprovalRef: "CHG-12-3"},
	}
	base, _, _ := strings.Cut(m.yaml, "policy: {type_approvals:")
	var behavior []string
	replan := func(out string, code int) plan.Plan {
		t.Helper()
		raw, err := json.Marshal(requests)
		if err != nil {
			t.Fatal(err)
		}
		m.yaml = base + "policy:\n  transformations: " + string(raw) + "\n  type_approvals: [" + strings.Join(behavior, ",") + "]\n"
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
		result := m.cli(t, code, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", out)
		var summary struct {
			Hash string `json:"plan_hash"`
		}
		if json.Unmarshal([]byte(result), &summary) != nil {
			t.Fatal("missing review summary")
		}
		p, err := plan.Read(m.file(out+"/plan.json"), summary.Hash)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	draft := replan("draft", 3)
	for _, o := range draft.Objects {
		if o.TypeApprovalHash != "" {
			behavior = append(behavior, o.TypeApprovalHash)
		}
	}
	for i, req := range requests {
		tr := draft.Objects[index].Mappings[req.Column-1].Transform
		if tr == nil || tr.Approved || tr.ApprovalRef != req.ApprovalRef {
			t.Fatal("missing approval request")
		}
		requests[i].ApprovalHash = tr.ApprovalHash
	}
	hash := requests[1].ApprovalHash
	requests[1].ApprovalHash = requests[0].ApprovalHash
	stale := replan("stale", 3)
	m.cli(t, 3, "capture", "--plan", "stale/plan.json", "--expected-plan-hash", stale.PlanHash,
		"--freeze-evidence", "freeze.json", "--out", "rejected.json")
	requests[1].ApprovalHash = hash
	m.plan = replan("approved", 0)
	if m.plan.Rules != plan.TransformRules || m.plan.PlanHash == draft.PlanHash || m.plan.PlanHash == stale.PlanHash {
		t.Fatal("missing approval binding")
	}
	m.db.SQL(t, "UPDATE dbark8.dbo.loss12 SET untouched='00:00:01.0000011' WHERE id=1")
	m.capture(t, "rejected.json", 3)
	if _, err := os.Stat(m.file("rejected.json")); !os.IsNotExist(err) {
		t.Fatal("unapproved loss published")
	}
	m.db.SQL(t, "UPDATE dbark8.dbo.loss12 SET untouched='00:00:01.0000010' WHERE id=1")
	sealed := m.capture(t, "capture.json", 0)
	if sealed.Encoding != capture.TransformEncoding || sealed.Tables[index].Preflight[1].Affected != 2 ||
		sealed.Tables[index].Preflight[2].Affected != 2 || sealed.Tables[index].Preflight[4].Affected != 0 {
		t.Fatal("wrong sealed loss counts")
	}
	writeFile(t, m.file("changed.yaml"), []byte(strings.Replace(m.yaml, "CHG-12-1", "CHG-OTHER", 1)))
	rejectOverrides := func(args ...string) {
		t.Helper()
		m.cli(t, 2, append(args, "--allow-lossy")...)
		m.cli(t, 2, append(args, "--transformation", plan.TruncateMicros)...)
		m.cli(t, 7, append(args, "--config", "changed.yaml")...)
	}
	rejectOverrides("capture", "--plan", "approved/plan.json", "--expected-plan-hash", m.plan.PlanHash,
		"--freeze-evidence", "freeze.json", "--out", "override.json")
	rejectOverrides(m.applyArgs("override")...)
	dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TABLE')`)

	// Same projection, different discarded digit. The sealed digest must
	// stop the claim and prevent publication of a successful receipt.
	drift := "UPDATE dbark8.dbo.loss12 SET tm='23:59:59.9999998' WHERE id=1"
	restore := "UPDATE dbark8.dbo.loss12 SET tm='23:59:59.9999999' WHERE id=1"
	if injectDrift {
		m.db.SQL(t, drift)
		m.cli(t, 7, m.applyArgs("run")...)
		dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBARK_PROBE."loss12" WHERE "id" IN (1,2))`)
		m.db.SQL(t, restore)
	} else {
		// Test successful recovery under the original unbroken freeze.
		m.stopDDL(t, testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults"), "before_activation", m.applyArgs("run")...)
	}
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	if injectDrift && prior == "" {
		// A recorded break stops recovery before re-planning, both with
		// an altered configuration and with the original approval.
		m.cli(t, 3, "resume", "--run-dir", "run", "--config", "changed.yaml")
		m.cli(t, 3, "resume", "--run-dir", "run")
		dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBARK_PROBE."loss12" WHERE "id" IN (1,2))`)
		return
	}
	rejectOverrides("resume", "--run-dir", "run")
	m.cli(t, 0, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."loss12")=4
AND EXISTS(SELECT 1 FROM DBARK_PROBE."loss12" WHERE "id"=1 AND TO_CHAR("tm",'HH24:MI:SS.FF6')='23:59:59.999999'
 AND TO_CHAR("z",'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM')='2024-03-01 13:30:00.1234567 +00:00')
AND EXISTS(SELECT 1 FROM DBARK_PROBE."loss12" WHERE "id"=3 AND "tm" IS NULL AND "z" IS NULL)
AND EXISTS(SELECT 1 FROM DBARK_PROBE."loss12" WHERE "id"=4 AND TO_CHAR("tm",'HH24:MI:SS.FF6')='00:00:00.000000'
 AND TO_CHAR("z",'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM')='2024-02-29 18:16:00.0000001 +00:00')`)
	rejectOverrides("verify", "--run-dir", "run")
	m.cli(t, 2, "verify", "--run-dir", "run", "--level", "sampled")
	out := m.cli(t, 0, "verify", "--run-dir", "run")
	if !strings.Contains(out, `"conclusion":"passed_with_approved_changes"`) || !strings.Contains(out, `"approved_loss_count":3`) {
		t.Fatal("CLI failed to disclose approved changes")
	}
	r := m.verify(t, 0)
	if r.Conclusion != "passed_with_approved_changes" || len(r.LossReport) != 3 || len(r.ApprovedLosses) != 3 {
		t.Fatal("incomplete loss report")
	}
	for i, want := range requests {
		got := r.LossReport[i]
		if got.TableID != id || got.Column != want.Column || got.ApprovalHash != want.ApprovalHash ||
			got.Rule != want.Rule || got.LossType != []string{"fractional_second_precision", "original_utc_offset", "fractional_second_precision"}[i] ||
			got.Affected != []int64{2, 2, 0}[i] {
			t.Fatal("incorrect per-column loss report")
		}
	}
	if prior != "" {
		m.bin = current
		after := m.verify(t, 0)
		if m.plan.FormatVersion != plan.TransformVersion || r.FormatVersion != 2 || after.FormatVersion != verify.FormatVersion ||
			after.IdentityHash != r.IdentityHash || !after.ScopeComplete || after.Scope.Basis != "legacy_selected_only" ||
			after.Conclusion != r.Conclusion || !slices.Equal(r.LossReport, after.LossReport) {
			t.Fatal("v3 transformation contract changed on upgrade")
		}
	}
	// Equal instants with distinct offsets would compare equal if verify
	// incorrectly applied the UTC rule to the target a second time.
	dest.Admin(t, `UPDATE DBARK_PROBE."loss12" SET "z"=TO_TIMESTAMP_TZ('2024-03-01 14:30:00.1234567 +01:00',
 'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM') WHERE "id"=1;
COMMIT;`)
	if failed := m.verify(t, 6); failed.Conclusion != "failed" || !failed.Tables[index].CaptureMatched ||
		len(failed.Tables[index].Differences) == 0 {
		t.Fatal("target was re-transformed")
	}
	dest.Admin(t, `UPDATE DBARK_PROBE."loss12" SET "z"=TO_TIMESTAMP_TZ('2024-03-01 13:30:00.1234567 +00:00',
 'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM') WHERE "id"=1;
COMMIT;`)
	m.db.SQL(t, drift)
	if failed := m.verify(t, 6); failed.Conclusion != "failed" || failed.Tables[index].CaptureMatched ||
		len(failed.Tables[index].Differences) != 0 {
		t.Fatal("lossy comparison obscured source drift")
	}
	m.db.SQL(t, restore)
	m.cli(t, 3, "verify", "--run-dir", "run")
}
