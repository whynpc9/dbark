//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target/dm8"
	"github.com/whynpc9/dbark/internal/testkit"
)

type gateResult struct {
	Status, State, Reason string
	Findings              []struct {
		Code         string
		Line, Column int
	}
}

func decodeGate(t *testing.T, out testkit.Output) gateResult {
	t.Helper()
	var r gateResult
	if out.Stdout != "" && json.Unmarshal([]byte(out.Stdout), &r) != nil {
		t.Fatalf("invalid JSON %+v", out)
	}
	return r
}

func TestProgSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("requires SQL Server and DM8")
	}
	dm := testkit.StartDM8(t)
	dm.PreparePrograms(t)
	dsn, ca := dm.Gateway(t)
	box, witness := dm.ProgramURLs(dsn)
	p := startProg(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	p.env = append(p.env, "BOX35="+box, "WIT35="+witness)
	a := p.agent
	a.Env = []string{"BOX35=" + box} // nothing else
	gate := func(code int, want string, args ...string) gateResult {
		t.Helper()
		out := a.CLI(t, args...)
		r := decodeGate(t, out)
		if out.Code != code || want != "" && r.State+":"+r.Reason != want {
			t.Fatalf("prog %v: want %d %q, got %+v", args, code, want, out)
		}
		return r
	}
	compile := func(name string) []string { return []string{"compile", name, "--config", "migration.yaml"} }

	p.run(t, 0, "inspect", "--config", "migration.yaml")
	p.run(t, 0, "triage")
	p.run(t, 0, p.initArgs("dbo.fn_net", "dbo.fn_total", "dbo.p_plain")...)
	a.Write(t, "dbo.fn_net", "target.sql", goodNet)
	gate(3, "", compile("dbo.fn_net")...) // no registered sandbox

	// A sandbox in use is never adopted.
	dm.Admin(t, `CREATE TABLE "DBARK_SANDBOX"."OTHER"(A INT);`)
	p.run(t, 3, "sandbox", "init", "--config", "migration.yaml")
	dm.Admin(t, `DROP TABLE "DBARK_SANDBOX"."OTHER";`)
	dm.Admin(t, `GRANT SELECT ON DBARK_BUSINESS.DBARK_WITNESS TO DBARK_SANDBOX;`)
	p.run(t, 7, "sandbox", "init", "--config", "migration.yaml")
	dm.Admin(t, `REVOKE SELECT ON DBARK_BUSINESS.DBARK_WITNESS FROM DBARK_SANDBOX;`)
	if got := p.run(t, 0, "sandbox", "init", "--config", "migration.yaml"); got["status"] != "sandbox_registered" {
		t.Fatal(got)
	}
	dm.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER IN ('DBARK_SANDBOX','DBARK_PROBE') AND OBJECT_TYPE<>'SCHEMA' AND OBJECT_TYPE<>'SCH')=0`)

	// The caller waits for the routine that it needs.
	a.Write(t, "dbo.fn_total", "target.sql", goodTotal)
	gate(3, "", compile("dbo.fn_total")...)

	// Wrong drafts stop in lint or in compile. The correction passes.
	secret := strings.Replace(goodNet, "RETURN AMOUNT * (1 - RATE);", "EXECUTE IMMEDIATE 'DROP TABLE X';\n  RETURN 1;", 1)
	invalid := strings.Replace(goodNet, "(1 - RATE)", "ABS(1, 2, 'NEVER_LOG_35')", 1)
	tries := a.Translate(t, "dbo.fn_net", secret, invalid, goodNet, "never reached")
	if len(tries) != 3 || tries[0].Lint.Code != 6 || tries[0].Compile != nil || tries[1].Compile == nil || tries[1].Compile.Code != 6 || tries[2].Compile.Code != 0 {
		t.Fatalf("attempts %+v", tries)
	}
	if r := decodeGate(t, tries[0].Lint); r.Findings[0].Code != "dynamic_sql" || r.Findings[0].Line != 7 {
		t.Fatalf("lint %+v", r)
	}
	r := decodeGate(t, *tries[1].Compile)
	if r.Status != "compile_failed" || r.State != "lint_ok" || r.Reason != "compile_failed" || r.Findings[0].Code != "object_invalid" || r.Findings[0].Line == 0 {
		t.Fatalf("compile %+v", r)
	}
	if r := decodeGate(t, *tries[2].Compile); r.State != "compiled" {
		t.Fatalf("compiled %+v", r)
	}
	if report := readFile(t, filepath.Join(a.Workspace(t, "dbo.fn_net"), "results/compile.json")); !strings.Contains(report, `"source_matches": true`) || !strings.Contains(report, `"type": "DECIMAL(5,4)"`) {
		t.Fatal("compile report", report)
	}
	gate(0, "compiled:test_not_run", compile("dbo.fn_total")...)
	dm.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_NAME IN ('fn_net','fn_total','Orders') AND STATUS='VALID' AND OBJECT_TYPE IN ('FUNCTION','TABLE'))=3`)
	gate(0, "compiled:test_not_run", "lint", "dbo.fn_total") // repeating a gate keeps later evidence

	// Procedures have a context already, but no gates in this version.
	a.Write(t, "dbo.p_plain", "target.sql", "CREATE PROCEDURE X AS BEGIN NULL; END;")
	gate(3, "", compile("dbo.p_plain")...)

	// A new callee invalidates what was compiled against the old one.
	gate(0, "compiled:test_not_run", compile("dbo.fn_net")...)
	gate(0, "lint_ok:dependencies_changed", "lint", "dbo.fn_total")
	gate(0, "compiled:test_not_run", compile("dbo.fn_total")...)
	a.Write(t, "dbo.fn_net", "target.sql", strings.ReplaceAll(goodNet, "\n", "\r\n")+"/* changed */\r\n")
	gate(3, "", compile("dbo.fn_total")...)
	gate(0, "compiled:test_not_run", compile("dbo.fn_net")...)
	gate(0, "compiled:test_not_run", compile("dbo.fn_total")...)

	// Another profile, or a server that is not the one in the profile.
	yaml := readFile(t, filepath.Join(p.dir, "migration.yaml"))
	writeFile(t, filepath.Join(p.dir, "migration.yaml"), []byte(strings.Replace(yaml, "evidence/programmability/dm8/", "evidence/dm8/gateway/", 1)))
	gate(7, "", compile("dbo.fn_net")...)
	writeFile(t, filepath.Join(p.dir, "migration.yaml"), []byte(yaml))
	refuseOtherServers(t, filepath.Join(p.dir, "migration.yaml"), map[string]string{"BOX35": box, "WIT35": witness, "DST35": dsn, "SRC35": "unused"})

	// Widened grants stop compile, although the profile still claims isolation.
	dm.Admin(t, `GRANT SELECT ON DBARK_BUSINESS.DBARK_WITNESS TO DBARK_SANDBOX;`)
	gate(7, "", compile("dbo.fn_net")...)
	dm.Admin(t, `REVOKE SELECT ON DBARK_BUSINESS.DBARK_WITNESS FROM DBARK_SANDBOX;`)

	// An unregistered object is never touched.
	dm.Admin(t, `CREATE TABLE "DBARK_SANDBOX"."FOREIGN"(A INT);`)
	gate(3, "", compile("dbo.fn_net")...)
	cleanup := []string{"sandbox", "cleanup", "--config", "migration.yaml"}
	preview := func() (objects, others int, hash string) {
		t.Helper()
		out := a.CLI(t, cleanup...)
		var v struct {
			Objects, Unregistered []any
			DryRun                bool   `json:"dry_run"`
			Hash                  string `json:"cleanup_hash"`
		}
		if out.Code != 0 || json.Unmarshal([]byte(out.Stdout), &v) != nil || !v.DryRun {
			t.Fatalf("cleanup preview %+v", out)
		}
		return len(v.Objects), len(v.Unregistered), v.Hash
	}
	n, others, hash := preview()
	if n != 3 || others != 1 {
		t.Fatal("preview", n, others)
	}
	gate(2, "", append(cleanup, "--yes")...)
	gate(7, "", append(cleanup, "--yes", "--expected-cleanup-hash", strings.Repeat("0", 64))...)
	dm.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_TYPE IN ('FUNCTION','TABLE'))=4`)
	p.run(t, 3, "sandbox", "init", "--config", "migration.yaml") // still in use

	// Changed records are found before any connection.
	records, err := filepath.Glob(filepath.Join(p.dir, "prog/sandbox/objects/*.json"))
	if err != nil || len(records) != 3 {
		t.Fatal(records, err)
	}
	old := readFile(t, records[0])
	writeFile(t, records[0], []byte(strings.Replace(old, `"kind": "`, `"kind": "x`, 1)))
	gate(7, "", cleanup...)
	writeFile(t, records[0], []byte(old))

	out := a.CLI(t, append(cleanup, "--yes", "--expected-cleanup-hash", hash)...)
	if out.Code != 0 || !strings.Contains(out.Stdout, "SANDBOX_CLEANED") {
		t.Fatalf("cleanup %+v", out)
	}
	dm.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_TYPE IN ('FUNCTION','TABLE') AND OBJECT_NAME='FOREIGN')=1`)
	dm.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_TYPE IN ('FUNCTION','TABLE'))=1`)
	if n, others, _ := preview(); n != 0 || others != 1 {
		t.Fatal("after cleanup", n, others)
	}
	gate(0, "lint_ok:object_changed", "lint", "dbo.fn_net")
}

// refuseOtherServers calls the adapter with profiles that differ from the
// live instance in one measured fact each.
func refuseOtherServers(t *testing.T, path string, env map[string]string) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	read := func() profile.Report {
		r, err := profile.Read(cfg.Target.ProfileFile)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	open := func(r profile.Report) error {
		box, err := dm8.OpenSandbox(t.Context(), cfg, r)
		if err == nil {
			box.Close()
		}
		return err
	}
	if err := open(read()); err != nil {
		t.Fatal("the unchanged profile must be accepted", err)
	}
	for name, change := range map[string]func(*profile.Report){
		"version":  func(r *profile.Report) { r.Profile.Environment.ProductVersion += "x" },
		"case":     func(r *profile.Report) { r.Profile.Environment.Settings["case_sensitive"] = "0" },
		"encoding": func(r *profile.Report) { r.Profile.Environment.Settings["encoding"] = "other" },
		"no proof": func(r *profile.Report) { delete(r.Profile.Capabilities, "prog_sandbox_isolation") },
	} {
		r := read()
		change(&r)
		if open(r) == nil {
			t.Error("compile accepted another", name)
		}
		if _, err := dm8.AdmitSandbox(t.Context(), cfg, r); err == nil {
			t.Error("sandbox init accepted another", name)
		}
	}
}
