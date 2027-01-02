//go:build dm8

package main_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/verify"
)

// Orders needs both a prerequisite function and a data-phase trigger
// deferral. Only the separate Events trigger receives a release approval.
func TestPrereqDeferredTriggerSQLServerDM8(t *testing.T) {
	const triggers = `CREATE TABLE dbo.Events(id int NOT NULL PRIMARY KEY,old_qty int NULL,new_qty int NULL)
CREATE TABLE dbo.Totals(id int NOT NULL PRIMARY KEY,n int NOT NULL)
INSERT dbo.Totals(id,n) VALUES(1,42)
GO
CREATE TRIGGER dbo.tr_orders ON dbo.Orders AFTER UPDATE AS
 UPDATE dbo.Totals SET n=n+(SELECT COUNT(*) FROM inserted) WHERE id=1;
GO
CREATE TRIGGER dbo.tr_count ON dbo.Events AFTER INSERT AS
 UPDATE dbo.Totals SET n=n+(SELECT COUNT(*) FROM inserted) WHERE id=1;
GO
`
	f := programSetupObjects(t, programSetupSpec{source: prereqSource + triggers, tables: 3, exclusions: 7, twin: true, prereq: true, objects: []string{netName}})
	m, base := f.data, f.data.plan
	id := func(name string) string {
		t.Helper()
		for _, o := range base.Objects {
			if o.Name == name {
				return o.StableID
			}
		}
		t.Fatal("missing fixture object", name)
		return ""
	}
	if base.Executable || !base.TriggerDeferred(id("tr_orders"), id("Orders")) ||
		!base.TriggerDeferred(id("tr_count"), id("Events")) || len(base.DeferredTriggers.Items) != 2 {
		t.Fatal("a deferral alone cannot approve a UDF call")
	}
	f.operator(t, 7, "bundle", "--prereq", "--trusted-signer", f.signer)
	review := f.prerequisiteDraft(t, netName, prereqSQL)
	f.run(t, 0, "approve", netName, "--approver", "operator", "--expected-review-hash", review, "--signing-key", f.key)
	hash := f.run(t, 0, "bundle", "--prereq", "--trusted-signer", f.signer)["prereq_hash"].(string)
	for _, d := range base.DeferredTriggers.Items {
		altered := strings.Replace(m.yaml, d.ExclusionHash, artifact.SHA256([]byte("other approval")), 1)
		if altered == m.yaml {
			t.Fatal("fixture did not change the exclusion")
		}
		writeFile(t, m.file("migration.yaml"), []byte(altered))
		m.cli(t, 7, prerequisitePlanArgs("stale", hash, f.signer)...)
	}
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	if err := os.Rename(m.file("approved"), m.file("base")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 0, prerequisitePlanArgs("approved", hash, f.signer)...)
	var final plan.Plan
	if artifact.Decode([]byte(readFile(t, m.file("approved/plan.json"))), &final) != nil || !final.Executable ||
		final.Prerequisites == nil || final.Prerequisites.Hash != hash || final.Prerequisites.BasePlanHash != base.PlanHash ||
		!slices.Equal(final.Prerequisites.DAG, []string{id("fn_net")}) ||
		final.DeferredTriggers == nil || !slices.Equal(final.DeferredTriggers.Items, base.DeferredTriggers.Items) {
		t.Fatal("lost the independent data and prerequisite approvals")
	}
	m.plan, f.hash = final, final.PlanHash
	t.Log("verified both deferrals and one prerequisite against the blocked draft")

	// Bind the program workspace to the final data plan. The prerequisite
	// was approved against the draft, so its approval cannot be replayed
	// as permission to install another function after data verification.
	const obj = "dbo.tr_count"
	f.run(t, 0, f.initArgs(netName, obj)...)
	f.operator(t, 7, "bundle", "--prereq", "--trusted-signer", f.signer)
	f.db.SQL(t, "USE twin35\nGO\nTRUNCATE TABLE dbo.Totals")
	index := slices.IndexFunc(triggerCases39, func(z triggerScenario) bool { return z.name == obj })
	if index < 0 {
		t.Fatal("missing multi-row trigger fixture")
	}
	f.triggerScenario(t, triggerCases39[index])
	v := f.run(t, 0, "bundle", "--trusted-signer", f.signer)
	raw := []byte(readFile(t, m.file("prog/prog-plan.json")))
	if artifact.Decode(raw, &f.plan) != nil || f.plan.Hash != v["prog_plan_hash"] || f.plan.PlanHash != final.PlanHash ||
		len(f.plan.Units) != 1 || f.plan.Units[0].Kind != inventory.Trigger || f.plan.Units[0].StableID != id("tr_count") ||
		f.plan.Units[0].Trigger == nil || !f.plan.Units[0].Trigger.Valid() {
		t.Fatal("deferred or prerequisite object entered the release without independent testing")
	}
	f.dm.Admin(t, grantPrograms)
	f.loadData(t)
	args := f.deployment()
	f.operator(t, 3, args...)
	first := m.verify(t, 0)
	if !first.ReadyForCutover || first.FormatVersion != verify.PrereqVersion || first.Prerequisites == nil ||
		first.Prerequisites.PlanHash != hash || first.Programmability != nil || first.Views.ResultValidated != "passed" {
		t.Fatal("incomplete pre-deployment verification")
	}
	f.dm.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TRIGGER')`)
	f.operator(t, 3, args...)
	f.dm.Admin(t, "GRANT CREATE TRIGGER TO DBARK_PROBE;")
	f.operator(t, 0, args...)
	after := m.verify(t, 0)
	if !after.ReadyForCutover || !after.Coverage.ExactTargetScope || after.Prerequisites == nil || after.Prerequisites.PlanHash != hash ||
		len(after.Prerequisites.Objects) != 1 || after.Prerequisites.Objects[0].Final != deploy.Verified ||
		after.Programmability == nil || after.Programmability.PlanHash != f.plan.Hash ||
		!slices.ContainsFunc(after.Programmability.Objects, func(o deploy.Object) bool { return o.StableID == id("tr_count") && o.Final == deploy.Verified }) {
		t.Fatal("full verification lost a phase of the program evidence")
	}
	f.dm.AssertSQL(t, `(SELECT COUNT(*) FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TRIGGER')=1
 AND EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='tr_count' AND OBJECT_TYPE='TRIGGER')
 AND (SELECT "n" FROM DBARK_PROBE."Totals" WHERE "id"=1)=42`)
	f.dm.Admin(t, `ALTER TRIGGER DBARK_PROBE."tr_count" DISABLE;`)
	m.verify(t, 7)
	f.assertNotReady(t)
}
