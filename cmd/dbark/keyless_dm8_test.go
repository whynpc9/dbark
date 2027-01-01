//go:build dm8

package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

func (m *migration) planDirect(t *testing.T, identity bool) {
	t.Helper()
	m.dir = t.TempDir()
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.yaml, _, _ = strings.Cut(m.yaml, "policy: {type_approvals:")
	m.yaml = strings.ReplaceAll(m.yaml, "dbo", "heaps")
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	args := []string{"plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out"}
	var preview struct {
		Restart []string `json:"restart_whole_table_if_direct"`
	}
	code := 0
	if identity {
		code = 3
	}
	if json.Unmarshal([]byte(m.cli(t, code, append(args, "default")...)), &preview) != nil || len(preview.Restart) == 0 {
		t.Fatal("missing cost warning before opting into whole-table restarts")
	}
	configure := func(approvals []config.StructureApproval) {
		t.Helper()
		policy := "policy: {no_stable_key: table_generation"
		if len(approvals) != 0 {
			data, err := json.Marshal(approvals)
			if err != nil {
				t.Fatal(err)
			}
			policy += ", structure_approvals: " + string(data)
		}
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml+policy+"}\n"))
	}
	configure(nil)
	if identity {
		var approvals []config.StructureApproval
		for _, o := range m.generatorPlan(t, "review", 3).Objects {
			for _, c := range o.Changes {
				if o.Name != "stamps17" || c.Action != "reseed_identity" {
					t.Fatal("unexpected approval", o.Name, c.Action)
				}
				approvals = append(approvals, config.StructureApproval{Action: c.Action, Column: c.Column, ObjectID: o.StableID, Approval: config.Approval{Ref: "HEAP17"}})
			}
		}
		if len(approvals) != 1 {
			t.Fatal("missing identity approval")
		}
		configure(approvals)
		for _, o := range m.generatorPlan(t, "draft", 3).Objects {
			if o.StableID == approvals[0].ObjectID {
				approvals[0].Hash = o.Changes[0].Hash
			}
		}
		configure(approvals)
	}
	result := m.cli(t, 0, append(args, "approved")...)
	var summary struct {
		Hash    string   `json:"plan_hash"`
		Restart []string `json:"restart_whole_table"`
	}
	if json.Unmarshal([]byte(result), &summary) != nil || !slices.Equal(summary.Restart, preview.Restart) {
		t.Fatal("missing whole-table cost warning")
	}
	var err error
	m.plan, err = plan.Read(m.file("approved/plan.json"), summary.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if identity {
		m.freezeGenerators(t)
	}
	sealed := m.capture(t, "capture.json", 0)
	for i, o := range m.plan.Tables() {
		c := sealed.Tables[i]
		if (o.Direct != nil) != slices.Contains(summary.Restart, o.StableID) || (o.Direct != nil) != (c.Whole != nil) || c.Whole != nil && c.Chunks != nil {
			t.Fatal("capture invented a source range")
		}
	}
}

func TestKeylessSQLServerDM8PriorRun(t *testing.T) {
	prev := os.Getenv("DBARK_RECOVERY_V2_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_RECOVERY_V2_ROOT to the pre-generation build")
	}
	checkPriorBinding(t, prev, 2)
}

func (m migration) loseRenameReply(t *testing.T, fault testkit.Binary, proxy *faultproxy.Proxy) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, string(fault), "resume", "--run-dir", "run")
	cmd.Dir = m.dir
	cmd.Env = append(append(os.Environ(), m.env...), "DBARK_TEST_POINT=before_rename_TABLE")
	var out bytes.Buffer
	cmd.Stdout = &out
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	log, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	s := bufio.NewScanner(log)
	for s.Scan() {
		m.safe(t, s.Text())
		if s.Text() == "DBARK_PAUSED before_rename_TABLE" {
			if err := proxy.ArmAfterSetup(); err != nil {
				t.Fatal(err)
			}
			if _, err := in.Write([]byte("g")); err != nil {
				t.Fatal(err)
			}
			in.Close()
		}
	}
	err = cmd.Wait()
	m.safe(t, out.String())
	if ctx.Err() != nil || err == nil || cmd.ProcessState.ExitCode() != 5 || !proxy.Dropped() || !strings.Contains(out.String(), "RECOVERY_REQUIRED") {
		t.Fatal("actual rename reply was not lost", err, out.String())
	}
}

func TestKeylessSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-keyless")
	}
	db := testkit.StartDM8(t)
	proxy, err := faultproxy.Start(t.Context(), db.Address)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	dsn, ca, routeNext := db.GatewayWithProxy(t, proxy)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	fault := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA heaps
GO
CREATE TABLE heaps.parents17 (id int NOT NULL PRIMARY KEY)
INSERT heaps.parents17 VALUES (1),(2)
CREATE TABLE heaps.events17 (n int, tag int, parent_id int,
 CONSTRAINT ck17 CHECK(n>0),
 CONSTRAINT fk17 FOREIGN KEY(parent_id) REFERENCES heaps.parents17(id))
CREATE INDEX ix17 ON heaps.events17(tag)
INSERT heaps.events17 VALUES(7,9,1),(7,9,1),(NULL,NULL,NULL),(7,9,1),(8,9,2),(NULL,NULL,NULL),(8,9,2)`)
	m.planDirect(t, false)
	original := m.hash
	// Reinsert in a different physical order without changing multiplicities.
	m.db.SQL(t, `USE dbark8
TRUNCATE TABLE heaps.events17
INSERT heaps.events17 VALUES(8,9,2),(8,9,2),(NULL,NULL,NULL),(NULL,NULL,NULL),(7,9,1),(7,9,1),(7,9,1)`)
	m.capture(t, "reordered.json", 0)
	if original != m.hash {
		t.Fatal("physical order changed the capture")
	}
	var tableID string
	for _, o := range m.plan.Tables() {
		if o.Name == "events17" {
			tableID = o.StableID
		}
	}
	if tableID == "" {
		t.Fatal("missing heap")
	}
	m.stopDDL(t, fault, "after_direct_batch", m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	stop := func(point string) {
		t.Helper()
		t.Log(point)
		m.stopDDL(t, fault, point, "resume", "--run-dir", "run")
	}
	assertPrivate := func(n int) {
		t.Helper()
		db.AssertSQL(t, fmt.Sprintf(`NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME IN ('events17','fk17','ck17','ix17'))
 AND (SELECT COUNT(*) FROM DBARK_PROBE.TABLE_GENERATIONS WHERE TABLE_ID='%s')=%d
 AND (SELECT COUNT(*) FROM DBARK_PROBE.TABLE_GENERATIONS WHERE TABLE_ID='%s' AND LOAD_STATE='RETIRED')=%d`, tableID, n, tableID, n-1))
	}
	assertPrivate(1)
	db.AssertSQL(t, `(SELECT SUM(ROW_QTY) FROM DBARK_PROBE.CHUNK_RECEIPTS WHERE TABLE_ID='`+tableID+`')=2`)
	for _, point := range []string{"after_rotation_intent", "after_replacement_create", "after_replacement_binding", "after_direct_eof"} {
		stop(point)
	}
	assertPrivate(2)
	if err := os.Remove(m.file("run/run.json")); err != nil {
		t.Fatal(err)
	}
	db.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBARK_PROBE.TABLE_RECEIPTS WHERE TABLE_ID='`+tableID+`')
 AND (SELECT SUM(ROW_QTY) FROM DBARK_PROBE.CHUNK_RECEIPTS WHERE TABLE_ID='`+tableID+`' AND GENERATION_NO=2)=7`)
	stop("after_direct_receipt")
	assertPrivate(3)
	b, err := load.ReadBinding(m.file("run"))
	if err != nil || len(b.Retired) != 2 {
		t.Fatal("missing previous stages", err)
	}
	i := slices.IndexFunc(b.Tables, func(g load.Generation) bool { return g.TableID == tableID })
	if i < 0 || b.Tables[i].Number != 3 {
		t.Fatal("did not replace unsealed copies")
	}
	name := func(g load.Generation) string {
		hash, _ := artifact.Hash([]string{"stage", b.RunID, tableID, fmt.Sprint(g.Number)})
		return `DBARK_PROBE."DBK_G_` + strings.ToUpper(hash[:32]) + `"`
	}
	stage := name(b.Tables[i])
	db.AssertSQL(t, `(SELECT COUNT(*) FROM `+name(b.Retired[0])+`)=2 AND (SELECT COUNT(*) FROM `+name(b.Retired[1])+`)=7 AND (SELECT COUNT(*) FROM `+stage+`)=7`)
	// A plausible total without the exact ordered set of batches is unsafe.
	db.Admin(t, `UPDATE DBARK_PROBE.TABLE_RECEIPTS SET CHUNK_QTY=3 WHERE TABLE_ID='`+tableID+`';
COMMIT;`)
	m.cli(t, 7, "resume", "--run-dir", "run")
	assertPrivate(3)
	db.Admin(t, `UPDATE DBARK_PROBE.TABLE_RECEIPTS SET CHUNK_QTY=4 WHERE TABLE_ID='`+tableID+`';
COMMIT;`)
	// A matching count and sealed transfer receipts cannot authorize publication.
	db.Admin(t, `UPDATE `+stage+` SET "n"=6 WHERE "n"=7; COMMIT;`)
	m.cli(t, 3, "resume", "--run-dir", "run")
	assertPrivate(3)
	db.Admin(t, `UPDATE `+stage+` SET "n"=7 WHERE "n"=6; COMMIT;`)
	stop("before_publish")
	assertPrivate(3)
	// Even with recorded intent an unrelated table must never be adopted.
	db.Admin(t, `CREATE TABLE DBARK_PROBE."events17" ("n" INT);`)
	m.cli(t, 7, "resume", "--run-dir", "run")
	db.AssertSQL(t, `(SELECT COUNT(*) FROM `+stage+`)=7 AND (SELECT COUNT(*) FROM DBARK_PROBE."events17")=0`)
	db.Admin(t, `DROP TABLE DBARK_PROBE."events17";`)
	routeNext()
	m.loseRenameReply(t, fault, proxy)
	db.AssertSQL(t, fmt.Sprintf(`EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='events17' AND OBJECT_ID=%d)
 AND NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME IN ('fk17','ck17','ix17'))`, b.Tables[i].PhysicalID))
	db.Admin(t, `ALTER TABLE DBARK_PROBE."events17" RENAME TO "moved17";
CREATE TABLE DBARK_PROBE."events17" ("n" INT);`)
	m.cli(t, 7, "resume", "--run-dir", "run")
	db.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."moved17")=7 AND (SELECT COUNT(*) FROM DBARK_PROBE."events17")=0`)
	db.Admin(t, `DROP TABLE DBARK_PROBE."events17";
ALTER TABLE DBARK_PROBE."moved17" RENAME TO "events17";`)
	noReplay := *m
	noReplay.bin = fault
	noReplay.env = append(slices.Clone(m.env), "DBARK_TEST_POINT=before_rename_TABLE")
	noReplay.cli(t, 0, "resume", "--run-dir", "run")
	progress := (recoveryCase{migration: m}).status(t)
	if len(progress.Retired) != 2 || !slices.Equal(progress.Tables, b.Tables) || progress.Target.LoadedRows != 9 ||
		progress.Target.CompletedChunks != 5 || len(progress.Differences) != 0 {
		t.Fatal("retired rows or batches counted toward progress", progress)
	}
	db.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."events17" WHERE "n"=7)=3
 AND (SELECT COUNT(*) FROM DBARK_PROBE."events17" WHERE "n" IS NULL)=2
 AND (SELECT COUNT(*) FROM DBARK_PROBE."events17" WHERE "n"=8)=2
 AND (SELECT COUNT(*) FROM DBARK_PROBE.TABLE_RECEIPTS WHERE TABLE_ID='`+tableID+`' AND GENERATION_NO=3)=1`)
	r := m.verify(t, 0)
	if r.Tables[i].Generation != 3 || r.Tables[i].Target.ExactCount != 7 {
		t.Fatal("wrong published generation")
	}
	// V04. Detect one extra, one missing and a same-count substitution.
	mismatch := func(count int64) {
		t.Helper()
		r := m.verify(t, 6).Tables[i]
		if r.Target.ExactCount != count || !r.CaptureMatched || len(r.Differences) == 0 ||
			!slices.Contains(r.Problems, "content_mismatch") || slices.Contains(r.Problems, "row_count_mismatch") != (count != 7) {
			t.Fatal("incorrect multiplicity evidence", count, r.Problems)
		}
		if r.Diagnosis != "canonical_row" || r.Truncated {
			t.Fatal("heap not compared by complete canonical row")
		}
		var excess, deficit int64
		for _, b := range r.Differences {
			for _, g := range b.Rows {
				if g.Kind != "multiplicity" || len(g.Fingerprint) != 64 || len(g.Columns) != 0 {
					t.Fatal("fabricated heap key or column")
				}
				excess += max(g.TargetRows-g.SourceRows, 0)
				deficit += max(g.SourceRows-g.TargetRows, 0)
			}
		}
		if excess != 1 && count >= 7 || deficit != 1 && count <= 7 || excess-deficit != count-7 {
			t.Fatal("wrong duplicate counts", excess, deficit)
		}
	}
	const addSeven = `INSERT INTO DBARK_PROBE."events17" VALUES(7,9,1);
`
	db.Admin(t, addSeven+"COMMIT;")
	mismatch(8)
	db.Admin(t, `DELETE FROM DBARK_PROBE."events17" WHERE "n"=7;
`+addSeven+addSeven+"COMMIT;")
	mismatch(6)
	db.Admin(t, `INSERT INTO DBARK_PROBE."events17" VALUES(8,9,2);
COMMIT;`)
	mismatch(7)
	db.Admin(t, `DELETE FROM DBARK_PROBE."events17" WHERE "n"=8;
INSERT INTO DBARK_PROBE."events17" VALUES(8,9,2);
INSERT INTO DBARK_PROBE."events17" VALUES(8,9,2);
`+addSeven+"COMMIT;")
	m.verify(t, 0)
}

func TestKeylessSQLServerDM8DelayedCommit(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-keyless")
	}
	db := testkit.StartDM8(t)
	dsn, ca := db.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA heaps
GO
CREATE TABLE heaps.stamps17 (id int IDENTITY(10,1) NOT NULL, tag int NOT NULL, CONSTRAINT uq17 UNIQUE (id))
INSERT heaps.stamps17 VALUES (1),(1),(2),(2),(2)`)
	m.planDirect(t, true)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("missing DM8 endpoint")
	}
	proxy, err := faultproxy.Start(t.Context(), u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	c := recoveryCase{migration: m, db8: db, user: "DBARK_PROBE", chunk: "direct_second"}
	before := c.disrupt(t, testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults"), "before_commit", "delay", proxy)
	c.approveResume(t)
	c.cli(t, 5, "resume", "--run-dir", "run")
	if s := c.status(t); s.Cache == nil || !slices.Equal(s.Cache.UnknownChunks, []string{before.Tables[0].BatchID(1)}) {
		t.Fatal("unresolved direct COMMIT disappeared", s)
	}
	db.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.TABLE_GENERATIONS)=1
 AND (SELECT COUNT(*) FROM DBARK_PROBE.CHUNK_RECEIPTS)=1
 AND NOT EXISTS(SELECT 1 FROM DBARK_PROBE.TABLE_RECEIPTS)
 AND NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME IN ('stamps17','uq17'))`)
	if err := proxy.Release(); err != nil {
		t.Fatal(err)
	}
	db.WaitSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.CHUNK_RECEIPTS WHERE GENERATION_NO=1)=2
 AND NOT EXISTS(SELECT 1 FROM V$SESSIONS WHERE USER_NAME='DBARK_PROBE' AND TRX_ID<>0)`, 8*time.Second)
	if !proxy.Dropped() {
		t.Fatal("did not lose the old COMMIT response")
	}
	c.cli(t, 0, "resume", "--run-dir", "run")
	db.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE.CHUNK_RECEIPTS WHERE GENERATION_NO=2)=3
 AND (SELECT COUNT(*) FROM DBARK_PROBE."stamps17")=5
 AND (SELECT COUNT(*) FROM DBARK_PROBE."stamps17" WHERE "id" BETWEEN 10 AND 14)=5`)
	if r := c.verify(t, 0); r.Tables[0].Generation != 2 || r.Identities != "validated" || len(r.Generators) != 1 {
		t.Fatal("missing generator evidence after replacement")
	}
	db.Admin(t, `INSERT INTO DBARK_PROBE."stamps17" ("tag") VALUES(3);
COMMIT;`)
	db.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."stamps17" WHERE "id"=15 AND "tag"=3)=1`)
}

func TestKeylessSQLServerDM8Empty(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-keyless")
	}
	db := testkit.StartDM8(t)
	dsn, ca := db.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA heaps
GO
CREATE TABLE heaps.empty17 (n int)
CREATE TABLE heaps.single17 (n int)
INSERT heaps.single17 VALUES (NULL)`)
	m.planDirect(t, false)
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	db.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."empty17")=0
 AND (SELECT COUNT(*) FROM DBARK_PROBE."single17" WHERE "n" IS NULL)=1
 AND (SELECT COUNT(*) FROM DBARK_PROBE.TABLE_RECEIPTS WHERE CHUNK_QTY=1 AND ROW_QTY=0)=1
 AND (SELECT COUNT(*) FROM DBARK_PROBE.CHUNK_RECEIPTS WHERE COMPLETED=1 AND ROW_QTY=0)=1`)
	if r := m.verify(t, 0); r.Coverage.Matched != 2 {
		t.Fatal("one of the direct tables was not verified")
	}
}

func TestKeylessSQLServerDM8Projection(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-keyless")
	}
	t.Run("unchanged", func(t *testing.T) { checkHeapProjection(t, false) })
	t.Run("source_drift", func(t *testing.T) { checkHeapProjection(t, true) })
}

func checkHeapProjection(t *testing.T, drift bool) {
	t.Helper()
	db := testkit.StartDM8(t)
	dsn, ca := db.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA heaps
GO
CREATE TABLE heaps.times17 (tm time(7))
INSERT heaps.times17 VALUES ('00:00:00.0000001'),('00:00:00.0000002'),(NULL)`)
	m.dir = t.TempDir()
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	base, _, _ := strings.Cut(m.yaml, "policy: {type_approvals:")
	base = strings.ReplaceAll(base, "dbo", "heaps")
	base = strings.Replace(base, "security: {", "security: {spool_dir: scratch, ", 1)
	base += "policy:\n  no_stable_key: table_generation\n"
	writeFile(t, m.file("migration.yaml"), []byte(base))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	o := m.generatorPlan(t, "review", 3).Tables()[0]
	changes := []config.Transformation{{TableID: o.StableID, Column: 1, Rule: plan.TruncateMicros, ApprovalRef: "HEAP17"}}
	var approvals []string
	configure := func() {
		t.Helper()
		data, err := json.Marshal(changes)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, m.file("migration.yaml"), []byte(base+"  transformations: "+string(data)+"\n  type_approvals: ["+strings.Join(approvals, ",")+"]\n"))
	}
	configure()
	draft := m.generatorPlan(t, "draft", 3).Tables()[0]
	changes[0].ApprovalHash = draft.Mappings[0].Transform.ApprovalHash
	if draft.TypeApprovalHash != "" {
		approvals = append(approvals, draft.TypeApprovalHash)
	}
	configure()
	m.plan = m.generatorPlan(t, "approved", 0)
	m.capture(t, "capture.json", 0)
	m.stopDDL(t, testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults"), "after_direct_receipt", m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	if drift {
		// These distinct originals project to the same DM8 value. Changing the
		// discarded digit preserves the affected count and projected digest.
		m.db.SQL(t, `UPDATE dbark8.heaps.times17 SET tm='00:00:00.0000003' WHERE tm='00:00:00.0000001'`)
		m.cli(t, 7, "resume", "--run-dir", "run")
		db.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='times17')`)
		m.db.SQL(t, `UPDATE dbark8.heaps.times17 SET tm='00:00:00.0000001' WHERE tm='00:00:00.0000003'`)
		m.cli(t, 3, "resume", "--run-dir", "run")
		db.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_NAME='times17')`)
		return
	}
	m.cli(t, 0, "resume", "--run-dir", "run")
	if r := m.verify(t, 0); len(r.LossReport) != 1 || r.LossReport[0].Affected != 2 || r.Tables[0].Target.ExactCount != 3 {
		t.Fatal("incorrect projected multiplicity or loss evidence")
	}
}
