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
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func TestViewsSQLServerDM8PriorRun(t *testing.T) {
	prev := os.Getenv("DBARK_V9_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_V9_ROOT to a pre-view build")
	}
	checkPriorBinding(t, prev, 3)
}

// Use the actual pre-fix writer so neither the inventory nor the approval
// needs to be patched to simulate an earlier v10 plan.
func TestViewsSQLServerDM8PriorExclusions(t *testing.T) {
	prev := os.Getenv("DBARK_EARLY_V10_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("set DBARK_EARLY_V10_ROOT to a build from d467ed6")
	}
	m := priorFunctionExclusions(t, prev, "", "")
	for _, o := range m.plan.Objects {
		if o.Kind == "view" && !slices.Contains(o.Dependencies, catalog.Dependency{Kind: "expression"}) {
			t.Fatal("expected a prior anonymous function dependency")
		}
	}
	m.capture(t, "prior.json", 0)
	m.bin = testkit.BuildTagged(t, "dbark", "dm8")
	m.capture(t, "capture.json", 0)
	m.db.SQL(t, `USE dbark8
GO
ALTER VIEW compat.v AS SELECT compat.fn(id)+compat.other(id)+1 AS i FROM compat.items`)
	m.capture(t, "drift.json", 7)
}

func priorFunctionExclusions(t *testing.T, prev, dsn, ca string) *migration {
	t.Helper()
	root, err := filepath.Abs(prev)
	if err != nil {
		t.Fatal(err)
	}
	m := prepare(t, testkit.Binary(filepath.Join(root, "bin/dbark")), dsn, ca)
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA compat
GO
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
CREATE TABLE compat.items (id INT PRIMARY KEY)
INSERT INTO compat.items VALUES (23)
GO
CREATE FUNCTION compat.fn(@i INT) RETURNS INT AS BEGIN RETURN @i+1 END
GO
CREATE FUNCTION compat.other(@i INT) RETURNS INT AS BEGIN RETURN @i-1 END
GO
CREATE VIEW compat.v AS SELECT compat.fn(id)+compat.other(id) AS i FROM compat.items`)
	m.dir = t.TempDir()
	base, _, _ := strings.Cut(m.yaml, "policy:")
	base = strings.ReplaceAll(base, "dbo", "compat")
	if dsn != "" {
		base = strings.Replace(base, "security: {", "security: {spool_dir: scratch, ", 1)
	}
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	writeFile(t, m.file("migration.yaml"), []byte(base))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	var excluded []config.Exclusion
	for _, o := range m.generatorPlan(t, "review", 3).Objects {
		if o.Kind != "table" {
			excluded = append(excluded, config.Exclusion{ObjectID: o.StableID, Reason: "manual",
				Approval: config.Approval{Ref: "COMPAT-71"}})
		}
	}
	if len(excluded) != 3 {
		t.Fatal("expected the view and both functions")
	}
	save := func() {
		t.Helper()
		e, err := json.Marshal(excluded)
		if err != nil {
			t.Fatal(err)
		}
		m.yaml = base + "policy: {exclusions: " + string(e) + "}\n"
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	}
	save()
	for _, o := range m.generatorPlan(t, "draft", 3).Objects {
		for i := range excluded {
			if o.StableID == excluded[i].ObjectID {
				excluded[i].Hash = o.Exclusion.Hash
			}
		}
	}
	save()
	m.plan = m.generatorPlan(t, "approved", 0)
	return m
}

func viewFixture(t *testing.T) (testkit.DM8, *migration) {
	t.Helper()
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-views")
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA views23
GO
CREATE TABLE views23.items (id INT NOT NULL PRIMARY KEY,grp INT,qty INT,label NVARCHAR(20))
INSERT views23.items VALUES(1,10,-7,N'中文'),(2,10,4,N''),(3,20,NULL,NULL),(4,20,NULL,NULL),(5,30,2,N'NEVER_LOG')
CREATE TABLE views23.groups23 (id INT PRIMARY KEY,code INT NOT NULL)
INSERT views23.groups23 VALUES(10,77),(20,99)`)
	m.dir = t.TempDir()
	m.yaml, _, _ = strings.Cut(m.yaml, "policy: {type_approvals:")
	m.yaml = strings.ReplaceAll(m.yaml, "dbo", "views23")
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	return dest, m
}

func TestViewsSQLServerDM8(t *testing.T) {
	dest, m := viewFixture(t)
	m.db.SQL(t, `USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
GO
CREATE VIEW views23.projected AS SELECT a.* FROM views23.items a /* NEVER_LOG */
GO
CREATE VIEW views23.joined23 AS
 SELECT p.id, g.code, p.qty / 3 AS q, p.qty % 3 AS r, CAST(p.qty AS BIGINT) AS wide,
 CASE WHEN p.qty IS NULL THEN 0 ELSE -p.qty END AS signed_qty,
 p.label + N'-' + p.label AS pair
 FROM views23.projected p LEFT JOIN views23.groups23 g ON p.grp=g.id
 WHERE NOT (p.id < 0) AND (p.qty IS NULL OR p.id>0)
GO
CREATE VIEW views23.totals AS
 SELECT a.grp,COUNT(*) AS n,COUNT(a.qty) AS present,SUM(a.qty) AS total,
 AVG(a.qty) AS mean23, MIN(a.qty) AS lo, MAX(a.qty) AS hi,
 CASE WHEN SUM(a.qty)>0 THEN 1 ELSE 0 END AS positive
 FROM views23.projected a GROUP BY a.grp
GO
CREATE VIEW views23.explicit23 ([alias], doubled) AS
 SELECT a.id,a.qty*2 FROM views23.items a INNER JOIN views23.groups23 b ON a.grp=b.id`)
	m.approve(t)
	if len(m.plan.Views()) != 4 || strings.Contains(readFile(t, m.file("approved/ddl.sql")), ".*") {
		t.Fatal("view DAG or star expansion")
	}
	for _, path := range []string{"inv.json", "approved/plan.json", "approved/ddl.sql"} {
		m.safe(t, readFile(t, m.file(path)))
	}
	proof := m.capture(t, "capture.json", 0)
	if len(proof.Views) != 4 {
		t.Fatal("missing view proofs")
	}
	dest.Admin(t, "REVOKE CREATE VIEW FROM DBARK_PROBE;")
	m.cli(t, 3, m.applyArgs("denied")...)
	dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE IN ('TABLE','VIEW'))`)
	dest.Admin(t, "GRANT CREATE VIEW TO DBARK_PROBE;")
	fault := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	m.stopDDL(t, fault, "before_activation", m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	dest.Admin(t, "REVOKE CREATE VIEW FROM DBARK_PROBE;")
	m.cli(t, 3, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBARK_PROBE.TABLE_RECEIPTS) AND NOT EXISTS(SELECT 1 FROM DBARK_PROBE."items")`)
	dest.Admin(t, "GRANT CREATE VIEW TO DBARK_PROBE;")
	m.stopDDL(t, fault, "before_view_create", "resume", "--run-dir", "run")
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.TABLE_RECEIPTS)=2 AND (SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS WHERE STEP_STATE='INTENT')=1`)
	m.stopDDL(t, fault, "after_view_publish", "resume", "--run-dir", "run")
	m.cli(t, 0, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."joined23")=5
 AND EXISTS(SELECT 1 FROM DBARK_PROBE."joined23" WHERE "id"=1 AND "q"=-2 AND "r"=-1 AND "pair"='中文-中文')
 AND EXISTS(SELECT 1 FROM DBARK_PROBE."joined23" WHERE "id"=5 AND "code" IS NULL)
 AND EXISTS(SELECT 1 FROM DBARK_PROBE."joined23" WHERE "id"=3 AND "pair" IS NULL)
 AND EXISTS(SELECT 1 FROM DBARK_PROBE."totals" WHERE "grp"=10 AND "mean23"=-1)
 AND EXISTS(SELECT 1 FROM DBARK_PROBE."totals" WHERE "grp"=20 AND "mean23" IS NULL AND "n"=2)`)
	r := m.verify(t, 0)
	if r.Views.Compiled != "passed" || r.Views.ResultValidated != "passed" || len(r.Views.Objects) != 4 {
		t.Fatalf("missing view coverage: %+v", r.Views)
	}
	for _, v := range r.Views.Objects {
		if v.Grade != "result_validated" || v.Problem != "" || v.TargetRows == nil || v.SourceRows == nil || *v.SourceRows != *v.TargetRows {
			t.Fatal(v)
		}
	}
	// A changed definition may return identical rows today. Catalog drift must
	// prevent both execution of the replacement and a stale cutover decision.
	dest.Admin(t, `CREATE OR REPLACE VIEW DBARK_PROBE."explicit23" ("alias","doubled") AS
 SELECT a."id",a."qty"*2 FROM DBARK_PROBE."items" a INNER JOIN DBARK_PROBE."groups23" b
 ON a."grp"=b."id" WHERE a."id">0;`)
	if r := m.verify(t, 6); r.Views.Compiled != "failed" || r.Views.ResultValidated != "failed" {
		t.Fatal(r.Views)
	}
}

func TestViewsSQLServerDM8ProjectionTypes(t *testing.T) {
	dest, m := viewFixture(t)
	m.db.SQL(t, `USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
CREATE TABLE views23.facts (
  id INT PRIMARY KEY, n TINYINT, b BIT, amt DECIMAL(18,3), day23 DATE,
  raw23 VARBINARY(8), fixed23 BINARY(2), guid23 UNIQUEIDENTIFIER, code VARCHAR(10), pad NCHAR(4))
INSERT views23.facts VALUES
 (1,255,1,123456789012345.678,'20260201',0x00FF,0x0102,'00112233-4455-6677-8899-AABBCCDDEEFF','',N'汉'),
 (2,0,0,-0.678,'20260209',0x,0xFFFF,NULL,'abc ',N''),
 (3,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL)
GO
CREATE VIEW views23.facts23 AS
 SELECT f.*, CAST(f.amt AS DECIMAL(20,4)) AS widened, f.code+'-'+f.code AS pair FROM views23.facts f
GO
CREATE VIEW views23.summary23 AS
 SELECT SUM(amt) AS total, MIN(day23) AS first23, MAX(day23) AS last23, SUM(n) AS sum23
 FROM views23.facts23`)
	m.approve(t)
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	dest.AssertSQL(t, `EXISTS(SELECT 1 FROM DBARK_PROBE."summary23" WHERE "total"=123456789012345 AND "sum23"=255)
 AND EXISTS(SELECT 1 FROM DBARK_PROBE."facts23" WHERE "id"=1 AND "pair"='-' AND "widened"=123456789012345.6780)`)
	r := m.verify(t, 0)
	if r.Views.ResultValidated != "passed" || len(r.Views.Objects) != 2 {
		t.Fatal(r.Views)
	}
}

func TestViewsSQLServerDM8ReviewedPackage(t *testing.T) {
	dest, m := viewFixture(t)
	m.db.SQL(t, `USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
GO
CREATE VIEW views23.manual23 AS
 WITH counts23 AS (SELECT qty FROM views23.items) SELECT qty FROM counts23`)
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	draft := m.generatorPlan(t, "review", 3)
	var a config.ViewApproval
	var typeApprovals []string
	for _, o := range draft.Objects {
		if o.TypeApprovalHash != "" {
			typeApprovals = append(typeApprovals, o.TypeApprovalHash)
		}
		if o.Kind == "view" {
			v := o.Conversion
			if o.Decision != plan.Blocked || v.Failure == nil || v.Failure.Construct != "WITH" || v.Failure.Line != 2 || len(v.Dependencies) != 1 {
				t.Fatalf("missing source rejection: %+v", v)
			}
			a = config.ViewApproval{
				ID: o.StableID, SourceDigest: o.DefinitionDigest, Grammar: v.Grammar,
				Target: o.TargetName, Columns: v.Columns, Dependencies: v.Dependencies,
				Ref: "DBA-23", Reason: "inline nonrecursive CTE", TestRecord: "TEST-23",
			}
		}
	}
	doc, err := json.Marshal(struct {
		config.ViewApproval
		SQL string `json:"sql"`
	}{a, `SELECT "qty" FROM "DBARK_PROBE"."items"`})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, m.file("view.json"), doc)
	m.yaml += "policy: {type_approvals: [" + strings.Join(typeApprovals, ",") + "], view_overrides: [{file: view.json, sha256: " + artifact.SHA256(doc) + "}]}\n"
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.plan = m.generatorPlan(t, "approved", 0)
	m.hash = m.exportPackage(t, "offline")
	m.env = []string{"SRC8=", m.env[1]}
	writeFile(t, m.file("view.json"), append(doc, ' '))
	m.cli(t, 2, m.importArgs("invalid")...)
	dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE IN ('TABLE','VIEW'))`)
	writeFile(t, m.file("view.json"), doc)
	m.cli(t, 0, m.importArgs("run")...)
	check := func(code int) verify.Report {
		t.Helper()
		m.cli(t, code, "verify", "--run-dir", "run", "--package", "offline")
		var report verify.Report
		if artifact.Decode([]byte(readFile(t, m.file("run/verify.json"))), &report) != nil || len(report.Views.Objects) != 1 || report.SourceProof != "sealed_independent_scan" {
			t.Fatal("missing offline view evidence")
		}
		return report
	}
	r := check(0)
	v := r.Views.Objects[0]
	if !r.ReadyForCutover || v.OverrideSHA256 != artifact.SHA256(doc) || v.Grade != "result_validated" || v.SourceRows == nil || *v.SourceRows != 5 {
		t.Fatal(v)
	}
	dest.Admin(t, `UPDATE DBARK_PROBE."items" SET "qty"=99 WHERE "id"=1; COMMIT;`)
	if r := check(6); r.Views.Compiled != "passed" || r.Views.ResultValidated != "failed" || r.Views.Objects[0].Problem != "view_result_mismatch" {
		t.Fatal(r.Views)
	}
}

func TestViewsSQLServerDM8ExportBudget(t *testing.T) {
	_, m := viewFixture(t)
	m.db.SQL(t, `USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
GO
CREATE VIEW views23.many23 AS SELECT a.id FROM views23.items a
  JOIN views23.items b ON b.id>0 JOIN views23.items c ON c.id>0
  JOIN views23.items d ON d.id>0 JOIN views23.items e ON e.id>0`)
	m.approve(t)
	m.exportPackage(t, "reference")
	manifest, err := os.Stat(m.file("reference/manifest.dbk"))
	if err != nil {
		t.Fatal(err)
	}
	// The first scan fits. After all table blocks are durable, the second
	// scan is one byte short of the 5^5 hashes and the encrypted page tag.
	const page = 3125*32 + 28
	m.limitPackageScratch(t, m.file("reference"), page-1-manifest.Size())
	m.cli(t, 3, m.exportArgs("bounded")...)
	if _, err := os.Stat(m.file("bounded/manifest.dbk")); !os.IsNotExist(err) {
		t.Fatal("over-budget view proof sealed")
	}
	m.limitPackageScratch(t, m.file("reference"), page-manifest.Size())
	m.exportPackage(t, "bounded")
}

func TestViewsSQLServerDM8Compiled(t *testing.T) {
	_, m := viewFixture(t)
	m.db.SQL(t, `USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
GO
CREATE VIEW views23.basic23 AS SELECT id FROM views23.items`)
	m.yaml += "verification: {views: compiled}\n"
	m.approve(t)
	if proof := m.capture(t, "capture.json", 0); len(proof.Views) > 0 {
		t.Fatal("unexpected result scan")
	}
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	r := m.verify(t, 0)
	if r.Views.Compiled != "passed" || r.Views.ResultValidated != "not_requested" || len(r.Views.Objects) != 1 || r.Views.Objects[0].Grade != "compiled" || r.Views.Objects[0].TargetRows != nil {
		t.Fatal(r.Views)
	}
}

func TestViewsSQLServerDM8Only(t *testing.T) {
	dest, m := viewFixture(t)
	m.db.SQL(t, `USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
GO
CREATE SCHEMA only23
GO
CREATE VIEW only23.constant23 AS SELECT 42 AS answer`)
	m.yaml = strings.ReplaceAll(m.yaml, "views23", "only23")
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	m.plan = m.generatorPlan(t, "approved", 0)
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	r := m.verify(t, 0)
	if r.Views.Compiled != "passed" || r.Views.ResultValidated != "passed" || len(r.Views.Objects) != 1 || len(r.Tables) != 0 {
		t.Fatal(r.Views)
	}
	dest.Admin(t, `DROP VIEW DBARK_PROBE."constant23";`)
	r = m.verify(t, 6)
	if r.Coverage.ExactTargetScope || r.Views.Compiled != "failed" || r.Views.Objects[0].Grade != "unverified" {
		t.Fatal("missing view still covered", r.Views)
	}
}

// The preflight must bind the private stage, while the final DDL references
// the published heap. An unanchored name after implicit commit is ambiguous.
func TestViewsSQLServerDM8Interrupted(t *testing.T) {
	dest, m := viewFixture(t)
	m.db.SQL(t, `USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
GO
CREATE SCHEMA staged23
GO
CREATE TABLE staged23.heap23 (n INT)
INSERT staged23.heap23 VALUES (1),(1),(NULL)
GO
CREATE VIEW staged23.frozen23 AS SELECT * FROM staged23.heap23`)
	m.yaml = strings.ReplaceAll(m.yaml, "views23", "staged23") + "policy: {no_stable_key: table_generation}\n"
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	m.plan = m.generatorPlan(t, "approved", 0)
	m.capture(t, "capture.json", 0)
	m.stopDDL(t, testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults"), "after_view_create", m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 7, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."frozen23")=3 AND
 (SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS WHERE STEP_STATE='INTENT' AND PHYSICAL_ID IS NULL)=1`)
}
