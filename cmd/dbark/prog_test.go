package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

// Everything before compile needs no target connection and no target driver.
func TestProgSQLServer(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	p := startProg(t, testkit.Build(t, "dbark"), "", "")
	if out := p.agent.CLI(t, "lint", "dbo.fn_net"); out.Code != 3 {
		t.Fatalf("lint without inspect: %+v", out)
	}
	got := p.run(t, 0, "inspect", "--config", "migration.yaml")
	if got["inventory_complete"] != true || got["object_count"] != 5.0 {
		t.Fatal("inspect", got)
	}
	p.run(t, 3, p.initArgs()...) // not triaged
	verdicts := func() string {
		var out []string
		for _, v := range p.run(t, 0, "triage")["items"].([]any) {
			i := v.(map[string]any)
			out = append(out, fmt.Sprintf("%s=%s%v", i["qualified_name"], i["verdict"], i["reasons"]))
		}
		return strings.Join(slices.Sorted(slices.Values(out)), " ")
	}
	want := "[dbo].[fn_net]=agent_eligible[] [dbo].[fn_total]=agent_eligible[] [dbo].[p_dynamic]=manual_only[dynamic_sql] [dbo].[p_plain]=agent_eligible[] [dbo].[p_remote]=blocked[cross_database]"
	if got := verdicts(); got != want {
		t.Fatalf("triage\n got %s\nwant %s", got, want)
	}

	// Exclusion needs a terminal and the exact name.
	for _, args := range [][]string{{"exclude", "dbo.p_plain", "--reason", "unused"}, {"exclude", "dbo.p_plain", "--reason", "unused", "--yes"}} {
		p.run(t, 2, args...)
	}
	if runtime.GOOS == "linux" {
		args := []string{"prog", "exclude", "dbo.p_plain", "--reason", "unused", "--move-to-app", "billing", "--json"}
		for answer, code := range map[string]int{"y": 2, "[dbo].[p_plain] ": 2} {
			if out := p.bin.RunTTY(t, p.dir, nil, "confirm: ", answer, args...); out.Code != code {
				t.Fatalf("exclude with %q: %+v", answer, out)
			}
		}
		if got := verdicts(); got != want {
			t.Fatal("a refused exclusion changed the triage", got)
		}
		if out := p.bin.RunTTY(t, p.dir, nil, "confirm: ", "[dbo].[p_plain]", args...); out.Code != 0 || !strings.Contains(out.Stdout, "prog_excluded") {
			t.Fatalf("exclude: %+v", out)
		}
		want = strings.Replace(want, "p_plain]=agent_eligible[]", "p_plain]=excluded[move_to_app]", 1)
		if got := verdicts(); got != want {
			t.Fatal("after exclude", got)
		}
	}

	p.run(t, 7, append([]string{"workspace", "init", "--config", "migration.yaml", "--plan", "approved/plan.json", "--expected-plan-hash"}, strings.Repeat("0", 64))...)
	p.run(t, 3, p.initArgs("dbo.p_remote")...)
	p.run(t, 2, p.initArgs("dbo.../../x")...)
	if items := p.run(t, 0, p.initArgs("dbo.fn_net", "dbo.fn_total")...)["workspaces"].([]any); len(items) != 2 || items[0].(map[string]any)["state"] != "pending" {
		t.Fatal("init", items)
	}
	// The agent's commands work without any credential.
	a := p.agent
	out := a.CLI(t, "context", "dbo.fn_total")
	var ctx struct {
		Target    struct{ Quoted, Header string } `json:"target"`
		Relations []struct{ Quoted string }       `json:"relations"`
		Routines  []struct{ Quoted string }       `json:"routines"`
		Blockers  []any                           `json:"blockers"`
	}
	if out.Code != 0 || json.Unmarshal([]byte(out.Stdout), &ctx) != nil || ctx.Target.Quoted != `"fn_total"` || len(ctx.Relations) != 1 || ctx.Relations[0].Quoted != `"Orders"` ||
		len(ctx.Routines) != 1 || ctx.Routines[0].Quoted != `"fn_net"` || len(ctx.Blockers) != 0 || ctx.Target.Header != `CREATE FUNCTION "fn_total"("ID" INT) RETURN DECIMAL(19,4) AS` {
		t.Fatalf("context: %+v", out)
	}
	expect := func(code int, want string, args ...string) string {
		t.Helper()
		out := a.CLI(t, args...)
		var r struct{ State, Reason string }
		if out.Code != code || out.Stdout != "" && json.Unmarshal([]byte(out.Stdout), &r) != nil || want != "" && r.State+":"+r.Reason != want {
			t.Fatalf("prog %v: want %d %s, got %+v", args, code, want, out)
		}
		return out.Stdout
	}
	if got := expect(6, "pending:no_target", "lint", "dbo.fn_net"); !strings.Contains(got, "missing_file") {
		t.Fatal(got)
	}
	a.Write(t, "dbo.fn_net", "target.sql", strings.Replace(goodNet, "RETURN AMOUNT;", "RETURN PRICE;", 1))
	if got := expect(6, "drafting:lint_failed", "lint", "dbo.fn_net"); !strings.Contains(got, `"code":"unknown_name","file":"target.sql","line":5,"column":12,"name":"PRICE"`) {
		t.Fatal(got)
	}
	a.Write(t, "dbo.fn_net", "target.sql", goodNet)
	expect(0, "lint_ok:compile_not_run", "lint", "dbo.fn_net")
	expect(3, "", "compile", "dbo.fn_net", "--config", "migration.yaml") // no sandbox

	ws := a.Workspace(t, "dbo.fn_net")
	// Notes are free. Every other change is noticed.
	a.Write(t, "dbo.fn_net", "notes.md", "why")
	if meta := readFile(t, filepath.Join(ws, "meta.json")); !strings.Contains(meta, `"state": "lint_ok"`) {
		t.Fatal("notes changed the state")
	}
	a.Write(t, "dbo.fn_net", "target.sql", goodNet+"\n")
	a.CLI(t, "context", "dbo.fn_net")
	if meta := readFile(t, filepath.Join(ws, "meta.json")); !strings.Contains(meta, `"state": "drafting"`) || !strings.Contains(meta, `"reason": "target_changed"`) {
		t.Fatal("changed target kept its state")
	}
	a.Write(t, "dbo.fn_net", "disposition.json", "{}")
	expect(6, "drafting:lint_failed", "lint", "dbo.fn_net")
	if err := os.Remove(filepath.Join(ws, "disposition.json")); err != nil {
		t.Fatal(err)
	}
	expect(0, "lint_ok:compile_not_run", "lint", "dbo.fn_net")

	for _, file := range []string{"source.sql", "outline.json", "context.json", "results/lint.json", "meta.json", "../prog.json", "../prog-inventory.json", "../prog-triage.json", "../plan/plan.json", "../profile/profile.json"} {
		restore := appendTo(t, filepath.Join(ws, file), " ")
		if code := a.CLI(t, "lint", "dbo.fn_net").Code; code != 7 {
			t.Errorf("changed %s: exit %d", file, code)
		}
		restore()
	}
	tamper := func(name string, do func() error, undo func() error) {
		t.Helper()
		if err := do(); err != nil {
			t.Fatal(err)
		}
		if code := a.CLI(t, "lint", "dbo.fn_net").Code; code != 7 {
			t.Errorf("%s: exit %d", name, code)
		}
		if err := undo(); err != nil {
			t.Fatal(err)
		}
	}
	at := func(name string) string { return filepath.Join(ws, name) }
	meta := readFile(t, at("meta.json"))
	tamper("forged state", func() error {
		return os.WriteFile(at("meta.json"), []byte(strings.Replace(meta, `"state": "lint_ok"`, `"state": "compiled"`, 1)), 0600)
	}, func() error { return os.WriteFile(at("meta.json"), []byte(meta), 0600) })
	tamper("extra result", func() error { return os.WriteFile(at("results/compile.json"), []byte("{}"), 0600) }, func() error { return os.Remove(at("results/compile.json")) })
	tamper("case variant", func() error { return os.WriteFile(at("Target.sql"), []byte("x"), 0600) }, func() error { return os.Remove(at("Target.sql")) })
	if runtime.GOOS != "windows" {
		tamper("target link", func() error { os.Rename(at("target.sql"), at("t")); return os.Symlink("t", at("target.sql")) },
			func() error { os.Remove(at("target.sql")); return os.Rename(at("t"), at("target.sql")) })
		tamper("source link", func() error { os.Rename(at("source.sql"), at("s")); return os.Symlink("s", at("source.sql")) },
			func() error { os.Remove(at("source.sql")); return os.Rename(at("s"), at("source.sql")) })
		tamper("results link", func() error { os.Rename(at("results"), at("r")); return os.Symlink("r", at("results")) },
			func() error { os.Remove(at("results")); return os.Rename(at("r"), at("results")) })
		tamper("open mode", func() error { return os.Chmod(at("context.json"), 0644) }, func() error { return os.Chmod(at("context.json"), 0600) })
	}
	expect(0, "lint_ok:compile_not_run", "lint", "dbo.fn_net")

	// A changed source stops init, and a new inventory makes the workspace stale.
	p.db.SQL(t, "USE prog35\nGO\nALTER FUNCTION dbo.fn_net(@amount decimal(19,4), @rate decimal(5,4)) RETURNS decimal(19,4) AS BEGIN RETURN 'NEVER_LOG_35' END")
	p.run(t, 7, p.initArgs("dbo.fn_net")...)
	p.run(t, 0, "inspect", "--config", "migration.yaml")
	p.run(t, 0, "triage")
	expect(3, "", "lint", "dbo.fn_net")
	if meta := readFile(t, at("meta.json")); !strings.Contains(meta, `"reason": "source_changed"`) {
		t.Fatal("stale workspace not marked")
	}
	p.run(t, 0, p.initArgs("dbo.fn_net")...)
	if meta := readFile(t, at("meta.json")); !strings.Contains(meta, `"state": "drafting"`) || readFile(t, at("target.sql")) != goodNet+"\n" {
		t.Fatal("init must keep the draft and drop its evidence")
	}
}
