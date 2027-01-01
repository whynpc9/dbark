//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestMigrateSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-cleanup")
	}
	db := testkit.StartDM8(t)
	dsn, ca := db.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	type result struct {
		Status  string `json:"status"`
		Plan    string `json:"plan_hash"`
		Capture string `json:"capture_hash"`
		Ready   bool   `json:"ready_for_cutover"`
		Stage   string `json:"stage"`
	}
	run := func(dir string, code int, args ...string) result {
		t.Helper()
		out := m.cli(t, code, append([]string{"migrate", "--work-dir", dir}, args...)...)
		var r result
		if json.Unmarshal([]byte(out), &r) != nil || r.Status == "" || r.Stage == "" || r.Ready != (code == 0) {
			t.Fatal("missing stage result", out)
		}
		return r
	}
	blocked, _, _ := strings.Cut(m.yaml, "policy:")
	writeFile(t, m.file("blocked.yaml"), []byte(blocked))
	run("work", 2, "--package-out", "work/run/package")
	if r := run("blocked", 3, "--config", "blocked.yaml", "--yes"); r.Stage != "plan" || r.Status != "blocked" {
		t.Fatal("ignored planning blockers", r)
	}
	p := run("work", 3, "--yes")
	if p.Status != "PLAN_APPROVAL_REQUIRED" || len(p.Plan) != 64 {
		t.Fatal("missing plan approval", p)
	}
	if _, err := plan.Read(m.file("work/plan/plan.json"), p.Plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.file("work/capture.json")); !os.IsNotExist(err) {
		t.Fatal("premature capture")
	}
	run("work", 7, "--expected-plan-hash", "wrong")
	approve := []string{"--expected-plan-hash", p.Plan}
	c := run("work", 3, append(approve, "--yes")...)
	if c.Status != "CAPTURE_APPROVAL_REQUIRED" || len(c.Capture) != 64 || c.Plan != p.Plan {
		t.Fatal("missing capture approval", c)
	}
	captured := readFile(t, m.file("work/capture.json"))
	writeFile(t, m.file("work/capture.json"), []byte(captured[:len(captured)/2]))
	run("work", 7, approve...)
	writeFile(t, m.file("work/capture.json"), []byte(captured))
	if retry := run("work", 3, approve...); retry.Capture != c.Capture {
		t.Fatal("lost capture approval after a retry")
	}
	run("work", 7, append(approve, "--yes", "--expected-capture-hash", "wrong")...)
	approve = append(approve, "--expected-capture-hash", c.Capture)
	if r := run("work", 3, approve...); r.Status != "CONFIRMATION_REQUIRED" {
		t.Fatal("no write confirmation", r)
	}
	db.AssertSQL(t, `NOT EXISTS (SELECT 1 FROM DBA_TABLES WHERE OWNER='DBARK_PROBE')`)
	approve = append(approve, "--yes")
	writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, "true", "false", 1)))
	run("work", 3, approve...)
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	db.Admin(t, "CREATE TABLE DBARK_PROBE.SENTINEL (ID INT);")
	run("work", 3, approve...)
	db.Admin(t, "DROP TABLE DBARK_PROBE.SENTINEL;")
	r := run("work", 0, approve...)
	if r.Status != "READY_FOR_CUTOVER" || r.Stage != "verify" || r.Plan != p.Plan || r.Capture != c.Capture || captured != readFile(t, m.file("work/capture.json")) {
		t.Fatal("migrate did not preserve the approved inputs", r)
	}
	for _, f := range []string{"inventory.json", "plan/ddl.sql", "run/verify-details.enc", "run/verify.json", "run/preparation.json", "run/recovery.json", "run/bootstrap.json", "run/run.json"} {
		if _, err := os.Stat(m.file("work/" + f)); err != nil {
			t.Fatal(err)
		}
	}
	b, err := load.ReadBinding(m.file("work/run"))
	if err != nil || b.PlanHash != p.Plan || b.CaptureHash != c.Capture {
		t.Fatal("wrong run", err)
	}
	run("work", 7, approve...)
	db.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."order""line]s")=5 AND EXISTS (SELECT 1 FROM DBARK_PROBE.MIGRATION_JOBS WHERE JOB_STATE='READY_FOR_CUTOVER')`)
	db.Admin(t, `UPDATE DBARK_PROBE.MIGRATION_JOBS SET JOB_STATE='WRITES_OPEN';
COMMIT;`)
	m.cli(t, 7, "cleanup", "--run-dir", "work/run")
	m.cli(t, 7, "resume", "--run-dir", "work/run")
	m.cli(t, 7, "verify", "--run-dir", "work/run")
	if out := m.cli(t, 0, "status", "--run-dir", "work/run"); !strings.Contains(out, "WRITES_OPEN") || strings.Contains(out, `"ready_for_cutover":true`) {
		t.Fatal("handoff not visible", out)
	}
	t.Run("lost commit response", func(t *testing.T) {
		other := isolated(t, db, m, "DBARK_UNKNOWN22")
		if err := os.Mkdir(other.file("work"), 0700); err != nil {
			t.Fatal(err)
		}
		for from, to := range map[string]string{"inv.json": "inventory.json", "approved": "plan", "capture.json": "capture.json"} {
			if err := os.Rename(other.file(from), other.file("work/"+to)); err != nil {
				t.Fatal(err)
			}
		}
		proxy, err := faultproxy.Start(t.Context(), other.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer proxy.Close()
		stopped := *other.migration
		stopped.bin = testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
		stopped.env = append(stopped.env, "DBARK_TEST_CHUNK="+other.chunk, "DBARK_TEST_PROXY="+proxy.Address())
		cmd := []string{"migrate", "--work-dir", "work", "--expected-plan-hash", other.plan.PlanHash, "--expected-capture-hash", other.hash, "--yes"}
		stopped.failAtCheckpoint(t, "before_commit", 5, func() {
			if err := proxy.Arm(); err != nil {
				t.Fatal(err)
			}
		}, cmd...)
		if !proxy.Dropped() {
			t.Fatal("commit reply was not lost")
		}
		other.cli(t, 5, cmd...)
		other.cli(t, 5, "cleanup", "--run-dir", "work/run")
		db.AssertSQL(t, other.sql(`EXISTS (SELECT 1 FROM SCHEMA10.MIGRATION_JOBS WHERE JOB_STATE='LOADING')
   AND (SELECT COUNT(*) FROM SCHEMA10."order""line]s")=4`))
		if _, err := os.Stat(other.file("work/run/verify.json")); !os.IsNotExist(err) {
			t.Fatal("verified unresolved run")
		}
		other.cli(t, 0, "resume", "--run-dir", "work/run")
		other.cli(t, 0, "verify", "--run-dir", "work/run")
		db.AssertSQL(t, other.sql(`(SELECT COUNT(*) FROM SCHEMA10."order""line]s")=5`))
	})
	t.Run("sealed package", func(t *testing.T) {
		other := isolated(t, db, m, "DBARK_PACKAGE22")
		cmd := []string{"migrate", "--work-dir", "chain", "--package-out", "frozen", "--expected-plan-hash", other.plan.PlanHash}
		var header result
		if out := other.cli(t, 3, cmd...); json.Unmarshal([]byte(out), &header) != nil || header.Status != "CAPTURE_APPROVAL_REQUIRED" || len(header.Capture) != 64 {
			t.Fatal("missing package approval", out)
		}
		other.env = []string{other.env[1], "SRC8="}
		writeFile(t, other.file("migration.yaml"), []byte(strings.Replace(other.yaml, "dsn_env: SRC8", "dsn_file: removed-after-export", 1)))
		if err := os.Remove(other.file("freeze.json")); err != nil {
			t.Fatal(err)
		}
		cmd = append(cmd, "--expected-capture-hash", header.Capture, "--yes")
		verified := other.cli(t, 0, cmd...)
		if !strings.Contains(verified, "READY_FOR_CUTOVER") {
			t.Fatal("incomplete package run", verified)
		}
		other.cli(t, 0, "cleanup", "--run-dir", "chain/run", "--package", "frozen")
		other.cli(t, 7, "cleanup", "--run-dir", "chain/run")
	})
}
