//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/bundle"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

const prereqSource = `SET QUOTED_IDENTIFIER ON
GO
CREATE FUNCTION dbo.fn_net(@x int) RETURNS int WITH SCHEMABINDING AS
BEGIN
  IF @x IS NULL /* NEVER_LOG_35 */ RETURN 0
  RETURN @x
END
GO
CREATE FUNCTION dbo.fn_total(@x int) RETURNS int AS
BEGIN
  IF @x IS NULL /* NEVER_LOG_35 */ RETURN 0
  RETURN @x
END
GO
CREATE TABLE dbo.Orders(id int NOT NULL PRIMARY KEY,amount decimal(19,4) NOT NULL,rate decimal(5,4) NOT NULL,
 quota int NULL CONSTRAINT default_quota DEFAULT dbo.fn_net(17),
 derived AS dbo.fn_net(id), CONSTRAINT positive_id CHECK(dbo.fn_net(id)>0))
GO
CREATE VIEW dbo.v_net AS SELECT dbo.fn_net(id) AS net FROM dbo.Orders
GO
CREATE PROCEDURE dbo.p_dynamic AS EXEC ('SELECT ''NEVER_LOG_35''')
GO
`

const prereqSQL = `CREATE FUNCTION "fn_net" FOR CALCULATE (X INT) RETURN INT DETERMINISTIC AS
BEGIN
  IF X IS NULL THEN
    RETURN 0;
  END IF;
  RETURN X; -- NEVER_LOG_35
END;
`

const prereqDisposition = `{"format_version":2,"strategy":"translate","reason":"checked integer contract","differences":[]}`

func (f *programFixture) prerequisiteDraft(t *testing.T, object, body string) string {
	t.Helper()
	cases := []corpusCase{{"null", "call: {arguments: {x: null}}\ncovers: [$0]"}, {"positive", "call: {arguments: {x: 7}}\ncovers: [$1]"}, {"negative", "call: {arguments: {x: -1}}\ncovers: [$1]"}}
	f.a.Write(t, object, "tests/cases.yaml", suiteText(object, f.branches(t, object), cases))
	f.a.Write(t, object, "disposition.json", prereqDisposition)
	f.a.Write(t, object, "notes.md", "self-reported-marker")
	f.a.Write(t, object, "provenance.json", `{"format_version":1,"agent":"scripted","model":"none","skill_version":"fixture","iterations":1}`)
	f.compile(t, object, body)
	f.test(t, 0, object)
	return f.review(t, object).ReviewHash
}

// Keep one real measured exception through test, item consent, release
// signing, packaging and plan reconstruction. It must never look like
// an unconditional equality, even if the table contains no negative key.
func (f *programFixture) prerequisiteDifference(t *testing.T) string {
	t.Helper()
	body := strings.Replace(prereqSQL, "RETURN X;", "IF X < 0 THEN RETURN 0; END IF; RETURN X;", 1)
	f.compile(t, netName, body)
	f.test(t, 6, netName)
	root := f.a.Workspace(t, netName)
	raw, err := artifact.ReadPrivate(root, workspace.ResultFile("test"), 32<<20)
	var r difftest.Report
	if err != nil || artifact.Decode(raw, &r) != nil {
		t.Fatal("missing private difference report")
	}
	i := slices.IndexFunc(r.Cases, func(c difftest.CaseResult) bool { return c.Name == "negative" })
	if i < 0 || r.Cases[i].Difference == nil || r.Cases[i].Difference.Observation != difftest.Return {
		t.Fatal("missing measured scalar difference")
	}
	f.a.Write(t, netName, "disposition.json", `{"format_version":2,"strategy":"translate","reason":"checked integer contract",
		"differences":[{"id":"novel","description":"map negative keys","reason":"fixture","impact":"negative keys",
		"case":"negative","observation":"return","difference_hash":"`+r.Cases[i].Difference.Hash+`"}]}`)
	f.compile(t, netName, body)
	f.test(t, 6, netName)
	confirmConsent(t, f.diffRun, netName, 0, "[dbo].[fn_net]\n", "--difference", "negative")
	f.test(t, 0, netName)
	d := f.review(t, netName)
	if len(d.Items) != 1 || !slices.Equal(d.Binding.ApprovedDifferences, []string{disposition.Novel}) {
		t.Fatal("missing per-case release decision")
	}
	args := f.signArgs(netName, d)
	f.operator(t, 3, args[:len(args)-2]...)
	f.operator(t, 7, "bundle", "--prereq", "--trusted-signer", f.signer)
	f.operator(t, 0, args...)
	return f.run(t, 0, "bundle", "--prereq", "--trusted-signer", f.signer)["prereq_hash"].(string)
}

func prerequisitePlanArgs(dir, expected, signer string) []string {
	return []string{"plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", dir, "--prereq", "prog/prog-plan.json", "--expected-prereq-hash", expected, "--trusted-signer", signer}
}

func (f *programFixture) rejectPrerequisiteChanges(t *testing.T, b bundle.Prerequisites, raw string) {
	t.Helper()
	m, h, base := f.data, b.Hash, b.BasePlanHash
	m.cli(t, 2, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "unconfirmed", "--prereq", "prog/prog-plan.json")
	m.cli(t, 2, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "detached", "--expected-prereq-hash", h)
	for label, yaml := range map[string]string{
		"profile":   strings.Replace(m.yaml, "/evidence/programmability/dm8/", "/evidence/dm8/gateway/", 1),
		"namespace": strings.Replace(m.yaml, "namespace: DBARK_PROBE", "namespace: DBARK_ANOTHER", 1),
		"exclusion": strings.Replace(m.yaml, "review independently", "different approval", 1),
	} {
		if yaml == m.yaml {
			t.Fatal("fixture did not change", label)
		}
		writeFile(t, m.file("migration.yaml"), []byte(yaml))
		m.cli(t, 7, prerequisitePlanArgs(label, h, f.signer)...)
	}
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	testReport := filepath.Join(f.a.Workspace(t, netName), workspace.ResultFile("test"))
	if err := os.Rename(testReport, m.file("withheld-test")); err != nil {
		t.Fatal(err)
	}
	f.operator(t, 7, "bundle", "--prereq", "--trusted-signer", f.signer)
	m.cli(t, 7, prerequisitePlanArgs("report-missing", h, f.signer)...)
	if err := os.Rename(m.file("withheld-test"), testReport); err != nil {
		t.Fatal(err)
	}
	approval := filepath.Join(f.a.Workspace(t, netName), workspace.ResultFile("approve"))
	if err := os.Rename(approval, m.file("withheld")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 7, prerequisitePlanArgs("approval-missing", h, f.signer)...)
	if err := os.Rename(m.file("withheld"), approval); err != nil {
		t.Fatal(err)
	}
	restoreApproval := appendTo(t, approval, " ")
	m.cli(t, 7, prerequisitePlanArgs("approval-modified", h, f.signer)...)
	restoreApproval()
	m.cli(t, 7, prerequisitePlanArgs("untrusted", h, strings.Repeat("0", 64))...)
	m.cli(t, 7, prerequisitePlanArgs("wrong", base, f.signer)...)
	restore := appendTo(t, m.file("prog/prog-plan.json"), " ")
	m.cli(t, 7, prerequisitePlanArgs("modified", h, f.signer)...)
	restore()
	// Even an authenticated file and a matching caller-supplied digest
	// cannot substitute another program run for the actual approvals.
	t.Run("other_program_run", func(t *testing.T) {
		for _, entry := range m.env {
			if secret, ok := strings.CutPrefix(entry, "KEY35="); ok {
				t.Setenv("PREREQ_TEST_KEY", secret)
			}
		}
		spec := b.Specification
		spec.RunID += "-other"
		other, err := bundle.New(spec, "PREREQ_TEST_KEY")
		if err != nil {
			t.Fatal("cannot prepare alternate manifest")
		}
		data, err := other.Encode()
		if err != nil {
			t.Fatal(err)
		}
		root, err := workspace.Open(m.file("prog"))
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := root.SaveBundle(data); err != nil {
			t.Fatal(err)
		}
		m.cli(t, 7, prerequisitePlanArgs("foreign", other.Hash, f.signer)...)
		if err := root.SaveBundle([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPrereqSQLServerDM8(t *testing.T) {
	f := programSetupObjects(t, programSetupSpec{source: prereqSource, tables: 1, exclusions: 5, twin: true, prereq: true, objects: []string{netName, totalName}})
	m := f.data
	var id string
	for _, o := range m.plan.Objects {
		if o.Name == "fn_net" {
			id = o.StableID
		}
	}
	if id == "" || m.plan.Executable || m.plan.FormatVersion != plan.PrereqVersion {
		t.Fatal("missing blocked prerequisite draft")
	}
	blocked := 0
	for _, o := range m.plan.Objects {
		if o.Name == "Orders" || o.Name == "default_quota" || o.Name == "positive_id" || o.Name == "v_net" {
			if o.Decision != plan.Blocked || !slices.ContainsFunc(o.Bindings, func(b plan.Binding) bool { return b.ObjectID == id && b.Status == "missing_prerequisite" }) {
				t.Fatal("unbound caller", o.Name, o.Reasons, o.Bindings)
			}
			blocked++
		}
	}
	if blocked != 4 {
		t.Fatal("did not inventory all four callers", blocked)
	}
	base := m.plan.PlanHash
	t.Log("initial plan blocked on DEFAULT, CHECK, computed column and view")
	f.operator(t, 7, "bundle", "--prereq", "--trusted-signer", f.signer)
	approve := func(object, hash string) {
		f.run(t, 0, "approve", object, "--approver", "operator", "--expected-review-hash", hash, "--signing-key", f.key)
	}
	approve(totalName, f.prerequisiteDraft(t, totalName, strings.ReplaceAll(strings.ReplaceAll(prereqSQL, "fn_net", "fn_total"), " DETERMINISTIC", "")))
	// A genuine approval for the exact function can waive testing for
	// after-full deployment. It cannot unlock any data dependency.
	f.compile(t, netName, prereqSQL)
	confirmConsent(t, f.diffRun, netName, 0, "未经差分测试 [dbo].[fn_net]\n", "--compiled-only")
	f.approveUntested(t, netName)
	f.operator(t, 7, "bundle", "--prereq", "--trusted-signer", f.signer)
	t.Log("signed compiled-only waiver rejected for the required function")
	hash := f.prerequisiteDraft(t, netName, strings.Replace(prereqSQL, " FOR CALCULATE", "", 1))
	f.operator(t, 7, "bundle", "--prereq", "--trusted-signer", f.signer)
	approve(netName, hash)
	f.operator(t, 7, "bundle", "--prereq")
	pack := func() string {
		return f.run(t, 0, "bundle", "--prereq", "--trusted-signer", f.signer)["prereq_hash"].(string)
	}
	m.cli(t, 7, prerequisitePlanArgs("missing-bundle", base, f.signer)...)
	plain := pack()
	m.cli(t, 3, prerequisitePlanArgs("plain", plain, f.signer)...)
	var unsatisfied plan.Plan
	if artifact.Decode([]byte(readFile(t, m.file("plain/plan.json"))), &unsatisfied) != nil || unsatisfied.Executable || !slices.ContainsFunc(unsatisfied.Objects, func(o plan.Entry) bool {
		return o.Name == "default_quota" && slices.Contains(o.Reasons, "dm8_default_requires_for_calculate") && slices.ContainsFunc(o.Bindings, func(b plan.Binding) bool { return b.ObjectID == id && b.Status == "missing_prerequisite" })
	}) {
		t.Fatal("ordinary approved deterministic function satisfied DEFAULT")
	}
	for _, o := range unsatisfied.Objects {
		if o.Name == "Orders" || o.Name == "positive_id" || o.Name == "v_net" {
			if !slices.ContainsFunc(o.Bindings, func(b plan.Binding) bool { return b.ObjectID == id && b.Status == "prerequisite" }) {
				t.Fatal("an independent call retained a DEFAULT-only blocker", o.Name)
			}
		}
	}
	scoped := f.prerequisiteDifference(t)
	m.cli(t, 0, prerequisitePlanArgs("scoped", scoped, f.signer)...)
	var scopedPlan plan.Plan
	if artifact.Decode([]byte(readFile(t, m.file("scoped/plan.json"))), &scopedPlan) != nil || !scopedPlan.Executable ||
		scopedPlan.Prerequisites == nil || len(scopedPlan.Prerequisites.Units) != 1 {
		t.Fatal("missing scoped prerequisite")
	}
	g := scopedPlan.Prerequisites.Units[0].Conditions
	if !g.Valid() || g.Mode != disposition.Tested || !slices.Equal(g.Differences, []string{disposition.Novel}) || len(g.Decisions) != 1 {
		t.Fatal("approved exception was lost in the data contract")
	}
	restoreConsent := appendTo(t, filepath.Join(f.a.Workspace(t, netName), workspace.ConsentFile), " ")
	m.cli(t, 7, prerequisitePlanArgs("tampered-consent", scoped, f.signer)...)
	restoreConsent()
	// The final migration uses an independently tested exact translation.
	f.a.Write(t, netName, "disposition.json", prereqDisposition)
	f.compile(t, netName, prereqSQL)
	f.test(t, 0, netName)
	approve(netName, f.review(t, netName).ReviewHash)
	h := pack()
	raw := readFile(t, m.file("prog/prog-plan.json"))
	m.safe(t, raw)
	var b bundle.Prerequisites
	if artifact.Decode([]byte(raw), &b) != nil || b.Hash != h || plain == h || scoped == h || b.BasePlanHash != base ||
		!slices.Equal(b.DAG, []string{id}) || len(b.Units) != 1 || pack() != h || raw != readFile(t, m.file("prog/prog-plan.json")) {
		t.Fatal("unstable or overbroad prerequisites")
	}
	u := b.Units[0]
	if !u.Conditions.Valid() || u.Conditions.Mode != disposition.Tested || !u.Deterministic || !u.ForCalculate ||
		len(u.Conditions.Differences)+len(u.Conditions.Decisions) != 0 {
		t.Fatal("final declaration or test decisions changed")
	}
	f.rejectPrerequisiteChanges(t, b, raw)
	m.cli(t, 0, prerequisitePlanArgs("first", h, f.signer)...)
	var first plan.Plan
	if artifact.Decode([]byte(readFile(t, m.file("first/plan.json"))), &first) != nil || !first.Executable {
		t.Fatal("invalid first approved contract")
	}
	changed := strings.Replace(prereqSQL, "RETURN X;", "RETURN X + 0;", 1)
	f.a.Write(t, netName, "target.sql", changed)
	m.cli(t, 7, prerequisitePlanArgs("stale", h, f.signer)...)
	f.compile(t, netName, changed)
	f.test(t, 0, netName)
	approve(netName, f.review(t, netName).ReviewHash)
	m.cli(t, 7, prerequisitePlanArgs("stale-approval", h, f.signer)...)
	previous := h
	h = pack()
	if previous == h {
		t.Fatal("changed approved content did not invalidate the manifest")
	}
	m.cli(t, 7, prerequisitePlanArgs("old-digest", previous, f.signer)...)
	m.cli(t, 0, prerequisitePlanArgs("final", h, f.signer)...)
	m.plan = plan.Plan{}
	if artifact.Decode([]byte(readFile(t, m.file("final/plan.json"))), &m.plan) != nil || m.plan.Prerequisites == nil || m.plan.Prerequisites.Hash != h || m.plan.PlanHash == base || m.plan.PlanHash == first.PlanHash || !m.plan.Executable {
		t.Fatal("unbound plan")
	}
	if _, err := plan.Read(m.file("final/plan.json"), first.PlanHash); err == nil {
		t.Fatal("earlier approval accepted after retranslation")
	}
	t.Log("rejected untrusted, altered, revoked and stale inputs, retranslation changed both digests")
	if err := os.Rename(m.file("prog"), m.file("removed")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(m.file("approved"), m.file("base")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(m.file("final"), m.file("approved")); err != nil {
		t.Fatal(err)
	}
	var header capture.Header
	if json.Unmarshal([]byte(m.cli(t, 0, "capture", "--plan", "approved/plan.json", "--expected-plan-hash", m.plan.PlanHash, "--freeze-evidence", "freeze.json", "--out", "capture.json")), &header) != nil || header.PlanHash != m.plan.PlanHash {
		t.Fatal("capture did not bind final plan")
	}
	m.hash = header.CaptureHash
	m.cli(t, 3, m.applyArgs("no-privilege")...)
	f.dm.Admin(t, grantPrograms)
	f.pauseCommand(t, "before_prereq_create_"+id, nil, -1, m.applyArgs("run")...)
	m.planForResume(t)
	resume := []string{"resume", "--run-dir", "run"}
	f.dm.Admin(t, foreignFunction)
	m.cli(t, 7, resume...)
	f.dm.Admin(t, dropForeign)
	f.pauseCommand(t, "after_prereq_create_"+id, nil, -1, resume...)
	f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='FUNCTION' AND OBJECT_NAME='fn_net') AND NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TABLE')`)
	f.dm.Admin(t, `CREATE TABLE DBARK_BUSINESS.PREREQ_ID AS SELECT OBJECT_ID FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='fn_net';`)
	f.dm.Admin(t, `GRANT EXECUTE ON DBARK_PROBE."fn_net" TO DBARK_BUSINESS;`)
	m.cli(t, 3, resume...)
	f.dm.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TABLE')`)
	f.dm.Admin(t, `REVOKE EXECUTE ON DBARK_PROBE."fn_net" FROM DBARK_BUSINESS;`)
	m.cli(t, 0, resume...)
	f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS S JOIN DBARK_PROBE.MIGRATION_JOBS J ON J.OWNER_RUN_ID=S.RUN_ID JOIN DBARK_BUSINESS.PREREQ_ID I ON I.OBJECT_ID=S.PHYSICAL_ID WHERE S.STEP_ID='`+id+`' AND S.STEP_STATE='EXPECTED')`)
	r := m.verify(t, 0)
	if r.FormatVersion != verify.PrereqVersion || r.Prerequisites == nil || r.Prerequisites.PlanHash != h || len(r.Prerequisites.Objects) != 1 || r.Prerequisites.Objects[0].Final != deploy.Verified ||
		r.Prerequisites.Objects[0].Mode != disposition.Tested || r.Prerequisites.Objects[0].CatalogVersion != disposition.CatalogVersion ||
		r.Prerequisites.CompiledOnly == nil || len(r.Prerequisites.CompiledOnly) != 0 || r.Views.ResultValidated != "passed" || r.Constraints != "validated" || !r.Coverage.ExactTargetScope {
		t.Fatal("prerequisite verification incomplete")
	}
	t.Log("run reconciled the original function before the control tables and passed full verification")
	m.cli(t, 0, "cleanup", "--dry-run", "--run-dir", "run", "--include-verify-details")
	f.dm.Admin(t, `CREATE TABLE DBARK_BUSINESS.EXPECTED_STEP AS SELECT EXPECTED_HASH FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+id+`';
UPDATE DBARK_PROBE.DDL_STEPS SET EXPECTED_HASH='`+strings.Repeat("0", 64)+`' WHERE STEP_ID='`+id+`';
COMMIT;`)
	m.cli(t, 7, "verify", "--level", "full", "--run-dir", "run")
	f.dm.AssertSQL(t, `(SELECT JOB_STATE FROM DBARK_PROBE.MIGRATION_JOBS)<>'READY_FOR_CUTOVER'`)
	f.dm.Admin(t, `UPDATE DBARK_PROBE.DDL_STEPS SET EXPECTED_HASH=(SELECT EXPECTED_HASH FROM DBARK_BUSINESS.EXPECTED_STEP) WHERE STEP_ID='`+id+`';
COMMIT;`)
	m.verify(t, 0)
	const alterDefault = `ALTER TABLE DBARK_PROBE."Orders" ALTER COLUMN "quota" SET DEFAULT `
	f.dm.Admin(t, alterDefault+"17;")
	if bad := m.verify(t, 6); bad.Constraints != "failed" || !slices.ContainsFunc(bad.Tables, func(table verify.Table) bool {
		return slices.ContainsFunc(table.TargetShape.Members, func(member verify.Member) bool { return member.Kind == structure.Default && !member.Validated })
	}) {
		t.Fatal("replacing a dynamic default with its current value was not detected")
	}
	f.dm.Admin(t, alterDefault+`("DBARK_PROBE"."fn_net"(17));`)
	m.verify(t, 0)
	// An unchanged count and a valid CHECK are not proof of data equality.
	f.dm.Admin(t, `UPDATE DBARK_PROBE."Orders" SET "amount"="amount"+1;
COMMIT;`)
	m.cli(t, 7, "verify", "--level", "full", "--run-dir", "run")
	f.dm.AssertSQL(t, `(SELECT JOB_STATE FROM DBARK_PROBE.MIGRATION_JOBS)<>'READY_FOR_CUTOVER'`)
	t.Log("ledger hash change, altered DEFAULT and external writer all revoked readiness")
	f.dm.Admin(t, `INSERT INTO DBARK_PROBE."Orders" ("id","amount","rate") VALUES(20,1,0);
INSERT INTO DBARK_PROBE."Orders" ("id","amount","rate","quota") VALUES(21,1,0,DEFAULT);
INSERT INTO DBARK_PROBE."Orders" ("id","amount","rate","quota") VALUES(22,1,0,NULL);
COMMIT;`)
	f.dm.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."Orders" WHERE ("id" IN (20,21) AND "quota"=17) OR ("id"=22 AND "quota" IS NULL))=3`)
	t.Log("omission, explicit DEFAULT and NULL preserved their distinct semantics")
	// The same column shape is no proof that the approved call survived.
	recapture := func(path string, code int) {
		t.Helper()
		m.cli(t, code, "capture", "--plan", "plan/plan.json", "--expected-plan-hash", m.plan.PlanHash, "--freeze-evidence", "freeze.json", "--out", path)
	}
	recapture("unchanged.json", 0)
	m.db.SQL(t, `USE prog35
GO
ALTER VIEW dbo.v_net AS SELECT dbo.fn_total(id) AS net FROM dbo.Orders`)
	recapture("drift.json", 7)
}

func TestPrereqPriorExclusionsSQLServerDM8(t *testing.T) {
	prev := os.Getenv("DBARK_VERIFY_V8_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_VERIFY_V8_ROOT to a v8 verification build, e.g. 8075cb7")
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m := priorFunctionExclusions(t, prev, dsn, ca)
	ambiguous := map[string]bool{}
	for _, o := range m.plan.Objects {
		if o.Kind != "view" || o.Decision != plan.Excluded || o.Exclusion == nil || !o.Exclusion.Approved {
			continue
		}
		for _, d := range o.Dependencies {
			if d.Kind == catalog.AmbiguousFunction && d.ObjectID != "" {
				ambiguous[d.ObjectID] = true
			}
		}
	}
	if m.plan.FormatVersion != plan.ViewVersion || m.plan.Prerequisites != nil || len(ambiguous) != 2 {
		t.Fatal("missing authentic v10 exclusion of ambiguous calls")
	}
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	m.planForResume(t)
	m.bin = testkit.BuildTagged(t, "dbark", "dm8")
	// New inspections retain these calls, but the old run must use v5.
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "current.json")
	if inv, err := catalog.Read(m.file("current.json")); err != nil || inv.FormatVersion != catalog.PrereqVersion || inv.InventoryHash == m.plan.InventoryHash {
		for _, o := range inv.Objects {
			if o.View != nil && o.View.Failure != nil {
				t.Log("view refusal", o.View.Failure.Reason)
			}
		}
		t.Fatal("current inspection did not preserve the function calls", inv.FormatVersion, err)
	}
	m.cli(t, 0, "status", "--run-dir", "run")
	m.cli(t, 0, "resume", "--run-dir", "run")
	if r := m.verify(t, 0); r.Prerequisites != nil || r.FormatVersion != verify.FormatVersion || !r.Coverage.ExactTargetScope {
		t.Fatal("old data scope changed on verification")
	}
	dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE IN ('FUNCTION','VIEW'))`)
}

func TestPrereqOfflineSQLServerDM8(t *testing.T) {
	// Only the caller appears in the table and view. Its callee must
	// precede it, including after an actual lost CREATE response.
	source := strings.Replace(prereqSource, "dbo.fn_total(@x int) RETURNS int AS", "dbo.fn_total(@x int) RETURNS int WITH SCHEMABINDING AS", 1)
	source = strings.Replace(source, "RETURN @x\nEND\nGO\nCREATE TABLE", "RETURN dbo.fn_net(@x)\nEND\nGO\nCREATE TABLE", 1)
	source = strings.ReplaceAll(source, "dbo.fn_net(id)", "dbo.fn_total(id)")
	source = strings.ReplaceAll(source, "dbo.fn_net(17)", "dbo.fn_total(17)")
	f := programSetupObjects(t, programSetupSpec{source: source, tables: 1, exclusions: 5, twin: true, prereq: true, objects: []string{netName, totalName}})
	m := f.data
	f.dm.Admin(t, grantPrograms)
	for i, object := range []string{netName, totalName} {
		body := prereqSQL
		if i != 0 {
			body = strings.Replace(body, "fn_net", "fn_total", 1)
			// The sandbox can compile a result-equivalent translation that
			// omits its source callee. It cannot authorize deploying that
			// extraneous function through the pre-table package.
			dropped := f.prerequisiteDraft(t, object, body)
			f.run(t, 0, "approve", object, "--approver", "offline-operator", "--expected-review-hash", dropped, "--signing-key", f.key)
			f.operator(t, 7, "bundle", "--prereq", "--trusted-signer", f.signer)
			body = strings.Replace(body, "RETURN X;", `RETURN "fn_net"(X);`, 1)
		}
		hash := f.prerequisiteDraft(t, object, body)
		f.run(t, 0, "approve", object, "--approver", "offline-operator", "--expected-review-hash", hash, "--signing-key", f.key)
		if i == 0 {
			f.operator(t, 7, "bundle", "--prereq", "--trusted-signer", f.signer)
		}
	}
	hash := f.run(t, 0, "bundle", "--prereq", "--trusted-signer", f.signer)["prereq_hash"].(string)
	if err := os.Rename(m.file("approved"), m.file("base")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 0, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "approved", "--prereq", "prog/prog-plan.json", "--expected-prereq-hash", hash, "--trusted-signer", f.signer)
	m.plan = plan.Plan{}
	path := m.file("approved/plan.json")
	raw := readFile(t, path)
	if artifact.Decode([]byte(raw), &m.plan) != nil || m.plan.Prerequisites == nil || len(m.plan.Prerequisites.DAG) != 2 {
		t.Fatal("missing offline prerequisites")
	}
	m.safe(t, raw)
	// Ciphertext is outside the deterministic plan hash. Authenticate it
	// before even trying a source or target statement.
	m.plan.PrerequisiteSQL[0] ^= 1
	corrupt, err := json.Marshal(m.plan)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, corrupt)
	m.cli(t, 7, m.exportArgs("corrupted")...)
	writeFile(t, path, []byte(raw))
	m.hash = m.exportPackage(t, "offline")
	for _, name := range []string{"prog", "approved", "freeze.json", "inv.json"} {
		if err := os.Rename(m.file(name), m.file("removed-"+name)); err != nil {
			t.Fatal(err)
		}
	}
	m.env = append(m.env, "SRC35=", "TWIN35=", "BOX35=", "WIT35=")
	f.env = m.env
	first, second := m.plan.Prerequisites.DAG[0], m.plan.Prerequisites.DAG[1]
	caller, ok := m.plan.Prerequisites.Find(second)
	if !ok || caller.Name != "fn_total" || !caller.ForCalculate || !caller.Deterministic || !slices.Equal(caller.Needs, []string{first}) {
		t.Fatal("lost the transitive program dependency")
	}
	f.route()
	f.pauseCommand(t, "before_prereq_send_"+first, func() {
		if err := f.proxy.ArmAfterSetup(); err != nil {
			t.Fatal(err)
		}
	}, 5, m.importArgs("run")...)
	if !f.proxy.Dropped() {
		t.Fatal("server response was not dropped")
	}
	f.dm.AssertSQL(t, `(SELECT COUNT(*) FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='FUNCTION' AND STATUS='VALID')=1
		AND NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TABLE')`)
	f.dm.Admin(t, `CREATE TABLE DBARK_BUSINESS.BEFORE_RETRY AS SELECT OBJECT_ID FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='FUNCTION';`)
	resume := []string{"resume", "--run-dir", "run", "--package", "offline"}
	f.pauseCommand(t, "after_prereq_publish_"+second, nil, -1, resume...)
	f.dm.AssertSQL(t, `(SELECT COUNT(*) FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='FUNCTION')=2 AND NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TABLE')`)
	m.cli(t, 0, resume...)
	f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBARK_PROBE.DDL_STEPS s JOIN DBARK_BUSINESS.BEFORE_RETRY b ON s.PHYSICAL_ID=b.OBJECT_ID WHERE s.STEP_ID='`+first+`' AND s.STEP_STATE='EXPECTED')`)
	f.dm.AssertSQL(t, `EXISTS(SELECT 1 FROM DBA_DEPENDENCIES WHERE OWNER='DBARK_PROBE' AND NAME='fn_total' AND TYPE='FUNCTION' AND REFERENCED_OWNER='DBARK_PROBE' AND REFERENCED_NAME='fn_net' AND REFERENCED_TYPE='FUNCTION')`)
	args := []string{"verify", "--level", "full", "--run-dir", "run", "--package", "offline"}
	m.cli(t, 0, args...)
	var report verify.Report
	if artifact.Decode([]byte(readFile(t, m.file("run/verify.json"))), &report) != nil || !report.ReadyForCutover || report.SourceProof != "sealed_independent_scan" || report.Prerequisites == nil || len(report.Prerequisites.Objects) != 2 || report.Views.ResultValidated != "passed" {
		t.Fatal("offline verification incomplete")
	}
	m.cli(t, 0, "cleanup", "--run-dir", "run", "--package", "offline", "--dry-run")
	t.Log("interrupted offline import retained both prerequisites, checked the sealed independent scan and allowed cleanup preflight")
	f.dm.Admin(t, `CREATE OR REPLACE FUNCTION DBARK_PROBE."fn_total"(X INT) RETURN INT AS
BEGIN RETURN X+1; END;
/
`)
	m.cli(t, 7, args...)
	f.dm.AssertSQL(t, `(SELECT JOB_STATE FROM DBARK_PROBE.MIGRATION_JOBS)<>'READY_FOR_CUTOVER'`)
}
