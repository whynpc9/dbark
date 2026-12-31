//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func TestStructureSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-structure")
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
SET QUOTED_IDENTIFIER ON
SET ANSI_NULLS ON
GO
CREATE SCHEMA shapes
GO
CREATE TABLE shapes.parent14 (id int PRIMARY KEY, code int, tenant int NOT NULL, opt int,
 derived AS tenant+1 PERSISTED NOT NULL, same_code AS code, twice AS code*2,
 CONSTRAINT uq_pair UNIQUE(tenant,code), CONSTRAINT uq_opt UNIQUE(opt))
CREATE TABLE shapes.line14 (id int PRIMARY KEY, tenant int, code int, units int DEFAULT(3), price int NOT NULL,
 total AS price*units, stored AS price+units PERSISTED, tail int,
 CONSTRAINT ck14 CHECK (price>0 AND (units IS NULL OR units>=0)),
 CONSTRAINT fk14 FOREIGN KEY(tenant,code) REFERENCES shapes.parent14(tenant,code) ON DELETE CASCADE ON UPDATE SET NULL)
CREATE INDEX by_price ON shapes.line14(price DESC,units)
CREATE UNIQUE INDEX by_tail ON shapes.line14(tail DESC,units)
INSERT shapes.parent14 VALUES(1,7,5,NULL),(2,NULL,6,3)
INSERT shapes.line14(id,tenant,code,price,tail) VALUES(1,5,7,10,200)
INSERT shapes.line14(id,tenant,code,price,units,tail) VALUES(2,6,NULL,2,NULL,NULL),(3,NULL,9,8,4,250)
ALTER TABLE shapes.line14 WITH NOCHECK ADD CONSTRAINT checked_late CHECK (price<>9)
ALTER TABLE shapes.line14 ADD CONSTRAINT disabled14 CHECK (price<99)
ALTER TABLE shapes.line14 NOCHECK CONSTRAINT disabled14`)
	m.dir = t.TempDir()
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	base, _, _ := strings.Cut(m.yaml, "policy: {type_approvals:")
	base = strings.ReplaceAll(base, "dbo", "shapes")
	base = strings.Replace(base, "security: {", "security: {spool_dir: scratch, ", 1)
	var approvals []config.StructureApproval
	configure := func() {
		t.Helper()
		raw, err := json.Marshal(approvals)
		if err != nil {
			t.Fatal(err)
		}
		m.yaml = base
		if len(approvals) > 0 {
			m.yaml += "policy: {structure_approvals: " + string(raw) + "}\n"
		}
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	}
	configure()
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	inv, err := catalog.Read(m.file("inv.json"))
	if err != nil || !inv.Complete || len(inv.Objects) != 11 {
		t.Fatal("structure discovery", err, len(inv.Objects), inv.Gaps)
	}
	makePlan := func(dir string, code int) plan.Plan {
		t.Helper()
		result := m.cli(t, code, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", dir)
		var h struct {
			Hash string `json:"plan_hash"`
		}
		if json.Unmarshal([]byte(result), &h) != nil {
			t.Fatal("invalid plan result")
		}
		p, err := plan.Read(m.file(dir+"/plan.json"), h.Hash)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	unapproved := makePlan("unapproved", 3)
	want := map[string]string{"by_tail": "accept_nulls", "uq_opt": "accept_nulls", "line14": "virtualize", "parent14": "virtualize", "disabled14": "validate", "checked_late": "validate"}
	var fkID string
	for _, o := range unapproved.Objects {
		if o.Name == "fk14" {
			fkID = o.StableID
		}
		action := want[o.Name]
		if action == "" {
			if len(o.Changes) != 0 || o.Decision == plan.Blocked {
				t.Errorf("unexpected %s %v %v", o.Name, o.Reasons, o.Changes)
			}
			continue
		}
		if !o.BehaviorChanged || o.Decision != plan.OverrideRequired || len(o.Changes) != 1 || o.Changes[0].Action != action ||
			o.Changes[0].Approved {
			t.Errorf("missing disclosure %s %v %v", o.Name, o.Reasons, o.Changes)
			continue
		}
		if action == "virtualize" && o.Name == "line14" {
			action = "materialize"
		}
		approvals = append(approvals, config.StructureApproval{ObjectID: o.StableID, Column: o.Changes[0].Column,
			Action: action, Approval: config.Approval{Ref: "DB-14"}})
		delete(want, o.Name)
	}
	if len(want) != 0 || fkID == "" {
		t.Fatal("missing approval candidates", want)
	}
	configure()
	draft := makePlan("draft", 3)
	for _, o := range draft.Objects {
		for _, c := range o.Changes {
			if c.Approved || len(c.Hash) != 64 {
				t.Fatal("invalid draft")
			}
			i := slices.IndexFunc(approvals, func(a config.StructureApproval) bool { return a.ObjectID == c.ObjectID && a.Column == c.Column })
			approvals[i].Hash = c.Hash
		}
	}
	slices.Reverse(approvals)
	configure()
	m.plan = makePlan("approved", 0)
	ddl := readFile(t, m.file("approved/ddl.sql"))
	for _, s := range []string{`"units" INT DEFAULT (3)`, `"total" INT GENERATED ALWAYS AS`, `"stored" INT,`, `UNIQUE ("tenant","code")`,
		`CREATE UNIQUE INDEX "by_tail"`, `"price" DESC,"units"`, `ON DELETE CASCADE ON UPDATE SET NULL`} {
		if !strings.Contains(ddl, s) {
			t.Fatalf("missing %s in %s", s, ddl)
		}
	}
	if strings.Index(ddl, "ALTER TABLE") < strings.LastIndex(ddl, "CREATE TABLE") || len(m.plan.Tables()) != 2 {
		t.Fatal("incorrect DDL phases")
	}
	sealed := m.capture(t, "capture.json", 0)
	if len(sealed.Tables) != 2 {
		t.Fatal("structural members must not become chunks")
	}
	dest.Admin(t, "REVOKE CREATE INDEX FROM DBARK_PROBE;")
	m.cli(t, 3, m.applyArgs("missing-privilege")...)
	dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TABLE')`)
	dest.Admin(t, "GRANT CREATE INDEX TO DBARK_PROBE;")
	fault := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	m.stopDDL(t, fault, "after_create_INDEX", m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	alter := `ALTER TABLE DBARK_PROBE."line14" `
	fk := alter + `ADD CONSTRAINT "fk14" FOREIGN KEY ("tenant","code") REFERENCES DBARK_PROBE."parent14" ("tenant","code") ON DELETE CASCADE`
	dropFK := alter + `DROP CONSTRAINT "fk14";`
	for _, point := range []string{"after_rename_INDEX", "before_create_CONSTRAINT", "after_create_CONSTRAINT", "after_rename_CONSTRAINT"} {
		m.stopDDL(t, fault, point, "resume", "--run-dir", "run")
		if point == "before_create_CONSTRAINT" {
			// A v2 INTENT cannot own an approved-name key before anchoring its ID.
			dest.Admin(t, fk+" ON UPDATE SET NULL;")
			m.cli(t, 7, "resume", "--run-dir", "run")
			dest.Admin(t, dropFK)
		}
	}
	m.cli(t, 0, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS WHERE STEP_STATE='EXPECTED')=5
 AND EXISTS (SELECT 1 FROM DBARK_PROBE."line14" WHERE "id"=1 AND "price"=10 AND "units"=3 AND "total"=30 AND "stored"=13 AND "tail"=200)
 AND EXISTS (SELECT 1 FROM DBARK_PROBE."line14" WHERE "id"=2 AND "units" IS NULL AND "total" IS NULL AND "stored" IS NULL)`)
	// A lost acknowledgement may leave the exact approved key present.
	// After its physical ID is anchored, even an absent key must stop.
	hideFK := alter + `RENAME CONSTRAINT "fk14" TO "saved_fk";`
	restoreFK := alter + `RENAME CONSTRAINT "saved_fk" TO "fk14";`
	resumeIntent := func(drop string, code int) {
		t.Helper()
		dest.Admin(t, drop+`
UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='LOADING';
UPDATE DBARK_PROBE.DDL_STEPS SET STEP_STATE='INTENT' WHERE STEP_ID='`+fkID+`';
COMMIT;`)
		m.cli(t, code, "resume", "--run-dir", "run")
	}
	resumeIntent("", 0)
	resumeIntent(hideFK, 7)
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE.DDL_STEPS WHERE STEP_ID='`+fkID+`' AND STEP_STATE='INTENT')`)
	resumeIntent(restoreFK, 0)
	r := m.verify(t, 0)
	if !r.ScopeComplete || len(r.StructureChanges) != 6 || r.Conclusion != "passed_with_approved_changes" ||
		r.Constraints != "validated" || len(r.Scope.Approved) != 11 || r.Coverage.Matched != 2 {
		t.Fatal("missing structural coverage", r.Conclusion, r.Constraints, r.Coverage)
	}
	var n int
	for _, table := range r.Tables {
		for _, member := range table.TargetShape.Members {
			if !member.Validated || len(member.Expected) != 64 || member.Expected != member.Observed {
				t.Fatal("unverified member", member)
			}
			n++
		}
	}
	if n != 13 {
		t.Fatal("wrong structural member count", n)
	}
	dest.Admin(t, `ALTER INDEX DBARK_PROBE."by_price" RENAME TO "saved_index";
ALTER INDEX DBARK_PROBE."saved_index" RENAME TO "by_price";`)
	m.verify(t, 0)
	replaceGeneration := `ALTER TABLE DBARK_PROBE."parent14" DROP COLUMN "twice";
ALTER TABLE DBARK_PROBE."parent14" ADD "twice" INT GENERATED ALWAYS AS (("code"*`
	for _, tc := range []struct{ name, kind, change, restore string }{
		{"update_action", structure.Foreign, dropFK + "\n" + fk + ";", dropFK + "\n" + fk + " ON UPDATE SET NULL;"},
		{"check_predicate", structure.Check, alter + `DROP CONSTRAINT "ck14";
` + alter + `ADD CONSTRAINT "ck14" CHECK ("price">0);`, alter + `DROP CONSTRAINT "ck14";
` + alter + `ADD CONSTRAINT "ck14" CHECK ("price">0 AND ("units" IS NULL OR "units">=0));`},
		{"index_direction", structure.Index, `DROP INDEX DBARK_PROBE."by_price";
CREATE INDEX DBARK_PROBE."by_price" ON DBARK_PROBE."line14" ("price" ASC,"units");`, `DROP INDEX DBARK_PROBE."by_price";
CREATE INDEX DBARK_PROBE."by_price" ON DBARK_PROBE."line14" ("price" DESC,"units");`},
		{"default", structure.Default, alter + `ALTER COLUMN "units" SET DEFAULT 4;`, alter + `ALTER COLUMN "units" SET DEFAULT 3;`},
		{"generation", structure.Generated, replaceGeneration + "3)) VIRTUAL;", replaceGeneration + "2)) VIRTUAL;"},
		{"uniqueness", structure.Index, `DROP INDEX DBARK_PROBE."by_tail";
CREATE INDEX DBARK_PROBE."by_tail" ON DBARK_PROBE."line14" ("tail" DESC,"units");`, `DROP INDEX DBARK_PROBE."by_tail";
CREATE UNIQUE INDEX DBARK_PROBE."by_tail" ON DBARK_PROBE."line14" ("tail" DESC,"units");`},
		{"disabled", structure.Check, alter + `DISABLE CONSTRAINT "ck14";`, alter + `ENABLE CONSTRAINT "ck14";`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest.Admin(t, tc.change)
			defer dest.Admin(t, tc.restore)
			bad := m.verify(t, 6)
			if bad.Constraints != "failed" || !slices.ContainsFunc(bad.Tables, func(table verify.Table) bool {
				return slices.ContainsFunc(table.TargetShape.Members, func(member verify.Member) bool { return member.Kind == tc.kind && !member.Validated })
			}) {
				t.Fatal("semantic drift not identified", bad.Constraints)
			}
		})
	}
	// The index definitions are restored, but DROP/CREATE produced new
	// physical IDs. The original ledger cannot attest to those objects.
	replaced := m.verify(t, 6)
	if !slices.ContainsFunc(replaced.Tables, func(table verify.Table) bool {
		s := table.TargetShape
		return s.Matches && s.Constraints && !s.Receipts
	}) {
		t.Fatal("missing physical replacement evidence")
	}
}

func TestStructureSQLServerDM8PriorRun(t *testing.T) {
	prev := os.Getenv("DBARK_V4_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_V4_ROOT to an extracted v4 build")
	}
	root, err := filepath.Abs(prev)
	if err != nil {
		t.Fatal(err)
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m := prepare(t, testkit.Binary(filepath.Join(root, "bin/dbark")), dsn, ca)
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
	if m.plan.FormatVersion != plan.ScopeVersion || before.FormatVersion != 3 || after.FormatVersion != verify.FormatVersion ||
		after.IdentityHash != before.IdentityHash || after.PlanHash != before.PlanHash || len(after.StructureChanges) != 0 || !after.ScopeComplete {
		t.Fatal("v4 approval changed during upgrade")
	}
}
