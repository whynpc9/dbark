//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func (m *migration) generatorPlan(t *testing.T, name string, code int) plan.Plan {
	t.Helper()
	out := m.cli(t, code, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", name)
	var h struct {
		Hash string `json:"plan_hash"`
	}
	if err := json.Unmarshal([]byte(out), &h); err != nil {
		t.Fatal(err)
	}
	p, err := plan.Read(m.file(name+"/plan.json"), h.Hash)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (m *migration) freezeGenerators(t *testing.T) {
	t.Helper()
	var proof capture.Freeze
	if err := json.Unmarshal([]byte(m.proof), &proof); err != nil {
		t.Fatal(err)
	}
	proof.GeneratorsFrozen = true
	proof.SequenceUsage = map[string]string{}
	for _, o := range m.plan.Generators() {
		if o.Kind == "sequence" {
			proof.SequenceUsage[o.StableID] = "catalog_defaults_only"
			if o.Counter.TableID == "" {
				proof.SequenceUsage[o.StableID] = "direct_calls_no_other_bindings"
			}
		}
	}
	proofJSON, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, m.file("freeze.json"), proofJSON)
}

func TestGeneratorsSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-generators")
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA gen15
GO
CREATE SEQUENCE gen15.by_data AS INT START WITH 11 INCREMENT BY 1 NO CACHE
CREATE SEQUENCE gen15.by_state AS INT START WITH 41 INCREMENT BY 1 MINVALUE 1 MAXVALUE 999 CACHE 10
CREATE SEQUENCE gen15.fresh_seq AS INT START WITH 8 INCREMENT BY 1 NO CACHE
CREATE SEQUENCE gen15.standalone AS BIGINT START WITH 77 INCREMENT BY 1 NO CACHE
CREATE TABLE gen15.hist (id BIGINT IDENTITY(17,1) PRIMARY KEY, x INT, n INT DEFAULT NEXT VALUE FOR gen15.by_data)
ALTER TABLE gen15.hist DROP COLUMN x
SET IDENTITY_INSERT gen15.hist ON
INSERT gen15.hist(id,n) VALUES (-10,5),(0,NULL),(77,1114),(9007199254740993,14)
SET IDENTITY_INSERT gen15.hist OFF
CREATE TABLE gen15.consumed (id INT IDENTITY(1000,1) PRIMARY KEY, n INT DEFAULT NEXT VALUE FOR gen15.by_state)
INSERT gen15.consumed DEFAULT VALUES
INSERT gen15.consumed DEFAULT VALUES
DELETE gen15.consumed
DBCC CHECKIDENT('gen15.consumed', RESEED, 2000) WITH NO_INFOMSGS
CREATE TABLE gen15.unused (id BIGINT IDENTITY(30,1) PRIMARY KEY)
CREATE TABLE gen15.emptied (id INT IDENTITY(30,1) PRIMARY KEY)
INSERT gen15.emptied DEFAULT VALUES
TRUNCATE TABLE gen15.emptied
DBCC CHECKIDENT('gen15.emptied', RESEED, -5) WITH NO_INFOMSGS
CREATE TABLE gen15.fresh (n INT PRIMARY KEY DEFAULT NEXT VALUE FOR gen15.fresh_seq, id INT IDENTITY(35,1))`)
	m.dir = t.TempDir()
	base, _, _ := strings.Cut(m.yaml, "policy: {type_approvals:")
	base = strings.ReplaceAll(base, "dbo", "gen15")
	base = strings.Replace(base, "security: {", "security: {spool_dir: scratch, ", 1)
	var approvals []config.StructureApproval
	configure := func() {
		t.Helper()
		m.yaml = base
		if len(approvals) != 0 {
			data, err := json.Marshal(approvals)
			if err != nil {
				t.Fatal(err)
			}
			m.yaml += "policy: {structure_approvals: " + string(data) + "}\n"
		}
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	}
	configure()
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	review := m.generatorPlan(t, "review", 3)
	want := map[string]string{"hist": "reseed_identity", "consumed": "reseed_identity", "fresh": "reseed_identity",
		"unused": "reseed_identity", "emptied": "reseed_identity", "by_state": "disable_cache"}
	for _, o := range review.Objects {
		if o.Decision == plan.Blocked || o.Decision == plan.Unverified {
			t.Fatalf("unexpected refusal %s %s %v", o.Name, o.Decision, o.Reasons)
		}
		for _, c := range o.Changes {
			if c.Action != want[o.Name] || c.Approved || o.Decision != plan.OverrideRequired {
				t.Fatal("missing generator disclosure", o.Name, c)
			}
			approvals = append(approvals, config.StructureApproval{Action: c.Action, Column: c.Column, ObjectID: o.StableID, Approval: config.Approval{Ref: "GEN15"}})
			delete(want, o.Name)
		}
	}
	if len(want) != 0 {
		t.Fatal("missing generator approvals", want)
	}
	configure()
	for _, o := range m.generatorPlan(t, "draft", 3).Objects {
		for _, c := range o.Changes {
			for i := range approvals {
				if approvals[i].ObjectID == o.StableID {
					approvals[i].Hash = c.Hash
				}
			}
		}
	}
	configure()
	m.plan = m.generatorPlan(t, "approved", 0)
	ddl := readFile(t, m.file("approved/ddl.sql"))
	if len(m.plan.Tables()) != 5 || len(m.plan.Generators()) != 9 || !strings.Contains(ddl, `"DBARK_PROBE"."by_data".NEXTVAL`) ||
		strings.LastIndex(ddl, "CREATE SEQUENCE") > strings.Index(ddl, "CREATE TABLE") || !strings.Contains(ddl, "IDENTITY(:dbark_capture_seed,1)") {
		t.Fatal("unexpected DDL order or generator mapping")
	}
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.capture(t, "no-freeze", 3)
	m.freezeGenerators(t)
	m.capture(t, "capture.json", 0)
	// No rows or last_value change on this never-used identity. The
	// pending reseed alone must invalidate the old capture.
	m.db.SQL(t, `USE dbark8
DBCC CHECKIDENT('gen15.unused', RESEED, 9007199254740995) WITH NO_INFOMSGS`)
	m.cli(t, 7, m.applyArgs("reseeded")...)
	if err := os.Rename(m.file("capture.json"), m.file("before-reseed")); err != nil {
		t.Fatal(err)
	}
	m.capture(t, "capture.json", 0)
	// Allocate a range without changing any table. The old epoch must now
	// fail preflight before creating the target namespace's control objects.
	m.db.SQL(t, `USE dbark8
DECLARE @v sql_variant
EXEC sys.sp_sequence_get_range @sequence_name='gen15.standalone', @range_size=4, @range_first_value=@v OUTPUT`)
	m.cli(t, 7, m.applyArgs("changed")...)
	if err := os.Rename(m.file("capture.json"), m.file("old")); err != nil {
		t.Fatal(err)
	}
	sealed := m.capture(t, "capture.json", 0)
	next := map[string]int64{"hist": 9007199254740994, "consumed": 2001, "fresh": 35, "unused": 9007199254740995, "emptied": -5,
		"by_data": 1115, "by_state": 43, "fresh_seq": 8, "standalone": 81}
	var seq string
	for i, o := range m.plan.Generators() {
		if o.Name == "by_data" {
			seq = o.StableID
		}
		if sealed.Generators[i].Next != next[o.Name] {
			t.Fatalf("unsafe continuation for %s", o.Name)
		}
		if o.Kind == "table" && sealed.Epoch.Positions[i].Called != (o.Name == "hist" || o.Name == "consumed") {
			t.Fatalf("incorrect source allocation flag for %s", o.Name)
		}
	}
	if got := m.db.SQL(t, `SELECT COUNT(*) FROM dbark8.sys.sequences WHERE name IN ('fresh_seq','by_data') AND last_used_value IS NULL`); got != "2" {
		t.Fatal("source sequence was probed")
	}
	dest.Admin(t, "REVOKE CREATE SEQUENCE FROM DBARK_PROBE;")
	m.cli(t, 3, m.applyArgs("no-privilege")...)
	dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE IN ('TABLE','SEQUENCE'))`)
	dest.Admin(t, "GRANT CREATE SEQUENCE TO DBARK_PROBE;")
	fault := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	interrupt := func(point string, args ...string) {
		t.Helper()
		m.stopDDL(t, fault, point, args...)
		dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS WHERE STEP_STATE='INTENT')=1
 AND (SELECT COUNT(*) FROM DBARK_PROBE.TABLE_RECEIPTS)=5`)
	}
	m.stopDDL(t, fault, "after_create_SEQUENCE", m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.stopDDL(t, fault, "after_rename_SEQUENCE", "resume", "--run-dir", "run")
	interrupt("before_sequence_alter", "resume", "--run-dir", "run")
	interrupt("after_sequence_alter", "resume", "--run-dir", "run")
	m.cli(t, 0, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.DDL_STEPS WHERE STEP_STATE='EXPECTED')=14
 AND (SELECT COUNT(*) FROM DBARK_PROBE."hist")=4 AND EXISTS(SELECT 1 FROM DBARK_PROBE."hist" WHERE "id"=0 AND "n" IS NULL)`)
	resume := func(change string, code int) {
		t.Helper()
		dest.Admin(t, change+`
UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='LOADING';
UPDATE DBARK_PROBE.DDL_STEPS SET STEP_STATE='INTENT' WHERE STEP_ID='`+seq+`';
COMMIT;`)
		m.cli(t, code, "resume", "--run-dir", "run")
	}
	resume("", 0)
	// The original intent is legitimate. A competing session advances
	// the sequence after inspection, at the last boundary before ALTER.
	dest.Admin(t, `ALTER SEQUENCE DBARK_PROBE."by_data" CURRENT VALUE 11;
UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='LOADING';
UPDATE DBARK_PROBE.DDL_STEPS SET STEP_STATE='INTENT' WHERE STEP_ID='`+seq+`';
COMMIT;`)
	paused := *m
	paused.bin = fault
	paused.failAtCheckpoint(t, "before_sequence_alter", 7, func() {
		dest.Admin(t, `ALTER SEQUENCE DBARK_PROBE."by_data" CURRENT VALUE 1116;`)
	}, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `(SELECT LAST_NUMBER FROM DBA_SEQUENCES WHERE SEQUENCE_OWNER='DBARK_PROBE' AND SEQUENCE_NAME='by_data')=1116`)
	resume(`ALTER SEQUENCE DBARK_PROBE."by_data" CURRENT VALUE 1116;`, 7)
	dest.AssertSQL(t, `(SELECT LAST_NUMBER FROM DBA_SEQUENCES WHERE SEQUENCE_OWNER='DBARK_PROBE' AND SEQUENCE_NAME='by_data')=1116`)
	resume(`ALTER SEQUENCE DBARK_PROBE."by_data" CURRENT VALUE 11;`, 0)
	r := m.verify(t, 0)
	if r.Identities != "validated" || r.Sequences != "validated" || r.Coverage.Matched != 5 || len(r.Generators) != 9 || r.Conclusion != "passed_with_approved_changes" {
		t.Fatal("missing generator evidence")
	}
	for _, g := range r.Generators {
		if g.TrialValues != 0 || !g.ContinuationMatches || !g.HighWaterMatches || !g.StepConfirmed || !g.StructureMatches {
			t.Fatal("invalid generator evidence", g)
		}
	}
	for _, file := range []string{"inv.json", "plan/plan.json", "plan/ddl.sql", "capture.json", "run/verify.json", "run/run.json"} {
		doc := readFile(t, m.file(file))
		if strings.Contains(doc, "9007199254740993") || strings.Contains(doc, "9007199254740994") || strings.Contains(doc, "9007199254740995") {
			t.Fatalf("cleartext boundary in %s", file)
		}
	}
	dest.Admin(t, `ALTER SEQUENCE DBARK_PROBE."by_state" INCREMENT BY 2;`)
	if bad := m.verify(t, 6); bad.Sequences != "failed" {
		t.Fatal("accepted changed increment")
	}
	dest.Admin(t, `ALTER SEQUENCE DBARK_PROBE."by_state" INCREMENT BY 1;`)
	m.verify(t, 0)
	// These trial writes happen only on this disposable database after
	// verification. Never rewind or clean the migrated generator on failure.
	dest.Admin(t, `SELECT DBARK_PROBE."standalone".NEXTVAL FROM DUAL;`)
	if bad := m.verify(t, 6); bad.Sequences != "failed" || bad.Identities != "validated" || bad.Coverage.Matched != 5 {
		t.Fatal("failed to distinguish sequence use from table drift")
	}
	dest.Admin(t, `INSERT INTO DBARK_PROBE."hist" DEFAULT VALUES;
INSERT INTO DBARK_PROBE."consumed" DEFAULT VALUES;
INSERT INTO DBARK_PROBE."fresh" DEFAULT VALUES;
INSERT INTO DBARK_PROBE."unused" DEFAULT VALUES;
INSERT INTO DBARK_PROBE."emptied" DEFAULT VALUES;
COMMIT;`)
	dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."hist" WHERE "id"=9007199254740994 AND "n"=1115)
 AND EXISTS (SELECT 1 FROM DBARK_PROBE."consumed" WHERE "id"=2001 AND "n"=43)
 AND EXISTS (SELECT 1 FROM DBARK_PROBE."unused" WHERE "id"=9007199254740995)
 AND EXISTS (SELECT 1 FROM DBARK_PROBE."emptied" WHERE "id"=-5)
 AND EXISTS (SELECT 1 FROM DBARK_PROBE."fresh" WHERE "id"=35 AND "n"=8)`)
	dest.Admin(t, `INSERT INTO DBARK_PROBE."hist" DEFAULT VALUES;
COMMIT;`)
	if bad := m.verify(t, 6); bad.Sequences != "failed" || bad.Identities != "failed" {
		t.Fatal("accepted post-cutover writes")
	}
	// End the freeze on this disposable source and confirm the actual first
	// values independently. Supply n explicitly to avoid using the sequence.
	m.db.SQL(t, `USE dbark8
INSERT gen15.unused DEFAULT VALUES
INSERT gen15.emptied DEFAULT VALUES
INSERT gen15.consumed(n) VALUES (NULL);
IF NOT EXISTS(SELECT 1 FROM gen15.unused WHERE id=9007199254740995)
 OR NOT EXISTS(SELECT 1 FROM gen15.emptied WHERE id=-5)
 OR NOT EXISTS(SELECT 1 FROM gen15.consumed WHERE id=2001)
 THROW 50000, 'unexpected source identity after reseed', 1;`)
}

func TestGeneratorsSQLServerDM8SequenceOnly(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-generators")
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA only15
GO
CREATE SEQUENCE only15.s AS INT START WITH 99 INCREMENT BY 1 MINVALUE 1 MAXVALUE 100 NO CACHE
DECLARE @v sql_variant
EXEC sys.sp_sequence_get_range @sequence_name='only15.s', @range_size=1, @range_first_value=@v OUTPUT`)
	m.dir = t.TempDir()
	base, _, _ := strings.Cut(m.yaml, "policy: {type_approvals:")
	m.yaml = strings.ReplaceAll(base, "dbo", "only15")
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	m.plan = m.generatorPlan(t, "approved", 0)
	m.freezeGenerators(t)
	sealed := m.capture(t, "capture.json", 0)
	if len(sealed.Tables) != 0 || len(sealed.Generators) != 1 || !sealed.Epoch.Positions[0].Called || sealed.Generators[0].Next != 100 {
		t.Fatal("lost single-value reservation at start")
	}
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 0, "resume", "--run-dir", "run")
	if r := m.verify(t, 0); r.Identities != "not_applicable" || r.Sequences != "validated" || r.Coverage.Approved != 0 || len(r.Generators) != 1 {
		t.Fatal("missing standalone evidence")
	}
	// Replacing an object with an identical next value must still invalidate
	// the original step's physical identity.
	dest.Admin(t, `DROP SEQUENCE DBARK_PROBE."s";
CREATE SEQUENCE DBARK_PROBE."s" START WITH 100 INCREMENT BY 1 MINVALUE 1 MAXVALUE 100 NOCYCLE NOCACHE;`)
	if r := m.verify(t, 6); r.Sequences != "failed" || r.Generators[0].StepConfirmed {
		t.Fatal("adopted a replacement sequence")
	}
	m.db.SQL(t, `USE dbark8
SELECT NEXT VALUE FOR only15.s`)
	if err := os.Rename(m.file("plan"), m.file("approved")); err != nil {
		t.Fatal(err)
	}
	m.capture(t, "exhausted.json", 3)
}

func TestGeneratorsSQLServerDM8PriorRun(t *testing.T) {
	prev := os.Getenv("DBARK_V5_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_V5_ROOT to an extracted v5 build")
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
	if m.plan.FormatVersion != plan.StructureVersion || before.FormatVersion != 4 || after.FormatVersion != verify.FormatVersion ||
		after.IdentityHash != before.IdentityHash || after.PlanHash != before.PlanHash || len(after.StructureChanges) != 0 || !after.ScopeComplete {
		t.Fatal("v5 approval changed during upgrade")
	}
}
