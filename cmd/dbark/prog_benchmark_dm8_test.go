//go:build dm8

package main_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/testkit/progbench"
)

const benchRoot = "../../benchmarks/programmability/tsql-to-dm8"

var dmKinds = map[string]string{"function": inventory.ScalarFunction, "procedure": inventory.Procedure, "trigger": inventory.Trigger}

type dmChallenge struct {
	progbench.Task
	progbench.Binding
	dir     string
	blocked string
	files   progbench.Files
}

func TestSkillBenchmarkSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_PROG_BENCH") != "1" {
		t.Skip("run make integration-prog-benchmark")
	}
	if os.Getenv("DBARK_RELEASE_BIN") != "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Fatal("require a local build and disposable SQL Server and DM8")
	}
	corpus, err := progbench.Load(benchRoot)
	if err != nil || corpus.Route != "tsql-to-dm8" {
		t.Fatal("invalid benchmark corpus")
	}
	// Only operator-owned source and schema files enter the native client.
	var ready, pending strings.Builder
	dialect, _ := lint.For("dm8")
	for _, task := range corpus.Tasks {
		sql := &ready
		if !slices.Contains(dialect.Kinds, dmKinds[task.Kind]) {
			sql = &pending
		}
		for _, file := range []string{"schema.sql", "source.sql"} {
			if b := corpus.Files[task.ID+"/"+file]; len(b) > 0 {
				sql.Write(b)
				sql.WriteString("\nGO\n")
			}
		}
	}
	d := startDiff(t, ready.String())
	d.run(t, 0, d.config("twin", "init")...)
	// Unsupported triggers block the data plan for their parent tables.
	// Inspect these tasks separately on the same disposable source server.
	if pending.Len() > 0 {
		d.db.SQL(t, "CREATE DATABASE pending45\nGO\nUSE pending45\nGO\n"+pending.String())
		op := d.agent
		op.Prog = "pending"
		op.Env = []string{strings.Replace(d.env[0], "database=prog35", "database=pending45", 1)}
		if op.CLI(t, d.config("inspect")...).Code != 0 || op.CLI(t, "triage").Code != 0 {
			t.Fatal("pending inventory failed")
		}
	}
	objects := dmChallenges(t, d, corpus)
	for _, c := range objects {
		if c.blocked != "" {
			t.Logf("%s: not_evaluable (%s)", c.ID, c.blocked)
			continue
		}
		c.controls(t, d)
	}
}

func dmChallenges(t *testing.T, d *diffRun, corpus progbench.Corpus) []dmChallenge {
	t.Helper()
	var objects []dmChallenge
	dialect, _ := lint.For("dm8")
	for _, task := range corpus.Tasks {
		expected := dmKinds[task.Kind]
		dir := filepath.Join(d.dir, d.a.Prog)
		unsupported := !slices.Contains(dialect.Kinds, expected)
		if unsupported {
			dir = filepath.Join(d.dir, "pending")
		}
		inv, err := inventory.Decode([]byte(readFile(t, filepath.Join(dir, workspace.InventoryFile))))
		var queue triage.Triage
		if err != nil || !inv.Complete || artifact.Decode([]byte(readFile(t, filepath.Join(dir, workspace.TriageFile))), &queue) != nil || queue.InventoryHash != inv.InventoryHash {
			t.Fatal("incomplete or inconsistent inventory")
		}
		c := dmChallenge{Task: task, files: corpus.Files.Below(task.ID)}
		for _, o := range inv.Objects {
			if o.Schema+"."+o.Name != task.Object || o.Kind != expected {
				continue
			}
			if c.StableID != "" {
				t.Fatal(task.ID, "ambiguous catalog identity")
			}
			c.StableID = o.StableID
			if o.Trigger != nil {
				c.TableID = o.Trigger.TableID
			}
		}
		var tableID string
		if task.Kind == "trigger" {
			schema, table, _ := strings.Cut(task.Table, ".")
			tableID = catalog.Key{Schema: schema, Kind: "table", Name: table}.ID(inv.Source)
		}
		if !task.Match(c.Binding, tableID, "") {
			t.Fatal(task.ID, "catalog binding mismatch")
		}
		item, ok := queue.Find(c.StableID)
		if !ok {
			t.Fatal(task.ID, "missing triage")
		}
		c.dir = filepath.Join(dir, c.StableID)
		if unsupported {
			c.blocked = "object_kind_not_supported"
		} else if item.Verdict != triage.Eligible {
			c.blocked = string(item.Verdict)
			t.Logf("%s: %s %v", task.ID, item.Verdict, item.Reasons)
		} else {
			out := d.a.CLI(t, "context", c.StableID)
			ctx, err := progctx.Decode([]byte(readFile(t, filepath.Join(c.dir, workspace.ContextFile))))
			if out.Code != 0 || err != nil || ctx.ProfileID != corpus.ProfileID || ctx.StableID != c.StableID ||
				ctx.SecretScan.Status != "clean" || ctx.SecretScan.ReviewRequired || ctx.Fixtures.Sensitive ||
				ctx.Fixtures.Mode != "synthetic_only" || ctx.Verdict != triage.Eligible || len(ctx.Blockers) > 0 {
				t.Fatal(task.ID, "context not safe to export")
			}
		}
		objects = append(objects, c)
	}
	return objects
}

// Each replay owns only the temporary copies it writes. It never edits the
// participant's snapshots or any evidence and registration files of dbark.
func (c dmChallenge) replay(t *testing.T, d *diffRun, draft progbench.Files) (progbench.Gate, *difftest.Report) {
	t.Helper()
	if c.blocked != "" || len(c.Draft(draft)) != len(draft) {
		t.Fatal(c.ID, "not eligible for replay")
	}
	for name, b := range draft {
		file := filepath.Join(c.dir, name)
		if err := artifact.WriteNew(file, b); err != nil {
			t.Fatal(c.ID, "cannot install snapshot")
		}
		defer func() {
			if os.Remove(file) != nil {
				t.Fatal(c.ID, "cannot retire snapshot")
			}
		}()
	}
	a, claim, out := d.a.Next(t, "benchmark", c.StableID)
	if out.Code != 0 || claim.ID != c.StableID || a.Claim == "" {
		t.Fatal(c.ID, "claim failed", out.Code)
	}
	var g progbench.Gate
	var r *difftest.Report
	for _, stage := range []string{"lint", "compile", "test"} {
		args := []string{stage, c.StableID}
		if stage != "lint" {
			args = d.config(args...)
		}
		out := a.Gate(t, args...)
		var raw []byte
		if stage == "test" && (out.Code == 0 || out.Code == 6) {
			raw = []byte(readFile(t, filepath.Join(c.dir, "results", "test.json")))
		}
		var err error
		g, r, err = progbench.Inspect(stage, c.StableID, draft["target.sql"], out.Code, out.Stdout, raw)
		if err != nil {
			t.Fatal(c.ID, stage, "inconsistent gate", out.Code)
		}
		if out.Code != 0 {
			break
		}
	}
	if a.Gate(t, "release", c.StableID).Code != 0 {
		t.Fatal(c.ID, "cannot release claim")
	}
	if g.Tested() {
		var review struct{ Status, State string }
		out := d.a.CLI(t, "review", c.StableID)
		if out.Code != 0 || json.Unmarshal([]byte(out.Stdout), &review) != nil || review.Status != "review_ready" || review.State != "tested" {
			t.Fatal(c.ID, "review failed")
		}
	}
	return g, r
}

func (c dmChallenge) controls(t *testing.T, d *diffRun) {
	t.Helper()
	ref := c.Draft(c.files.Below("reference"))
	gate, report := c.replay(t, d, ref)
	if !gate.Tested() || progbench.Oracle(gate, report, c.files["reference/expected.json"]) != "equal" {
		t.Fatal(c.ID, "invalid reference", gate.Stage, gate.Exit, gate.Reasons, gate.Findings)
	}
	t.Logf("%s: reference %d cases", c.ID, gate.Cases)
	mutants := c.files.Below("mutants")
	for _, name := range slices.Sorted(maps.Keys(mutants)) {
		wrong := maps.Clone(ref)
		wrong["target.sql"] = mutants[name]
		g, r := c.replay(t, d, wrong)
		if g.Stage != "test" || g.Exit != 6 || g.Different == 0 || progbench.Oracle(g, r, c.files["reference/expected.json"]) != "differ" {
			t.Fatal(c.ID, name, "invalid mutation result", g.Stage, g.Exit, g.Reasons, g.Findings)
		}
		t.Logf("%s: %s rejected %v", c.ID, name, g.Reasons)
	}
}
