//go:build dm8

package main_test

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	manifest progbench.Manifest
	context  progctx.Context
	public   progbench.Files
	dir      string
	blocked  string
	files    progbench.Files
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
	mode, dir := os.Getenv("BENCH_MODE"), os.Getenv("BENCH_DIR")
	if mode == "" {
		mode = "reference"
	}
	if mode == "reference" && dir == "" {
		dir = filepath.Join(t.TempDir(), "reference")
	}
	if !slices.Contains([]string{"reference", "prepare", "feedback", "score"}, mode) || !filepath.IsAbs(dir) {
		t.Fatal("use reference, prepare, feedback or score and an absolute private BENCH_DIR")
	}
	d := startDMBenchmark(t, corpus)
	version := d.bin.Run(t, "version", "--verbose")
	build, err := progbench.ReadBuild("../..", string(d.bin), "dm8", version.Stdout)
	if version.Code != 0 || err != nil {
		t.Fatal("invalid benchmark CLI identity")
	}
	src, err := progbench.ReadEndpoint("../../evidence/source/sqlserver/profile.json")
	if err != nil {
		t.Fatal("invalid source profile")
	}
	target, err := progbench.ReadEndpoint("../../evidence/programmability/dm8/profile.json")
	if err != nil || target.ProfileID != corpus.ProfileID {
		t.Fatal("invalid target profile")
	}
	objects := dmChallenges(t, d, corpus, src, target)
	skills, release, err := progbench.ReleaseSkills("../..", build.BinaryHash, corpus.Route, corpus.ProfileID)
	if err != nil || build.Version != "dev" && build.Version != release {
		t.Fatal("invalid release skills or version")
	}
	workspaces := map[string]progbench.Files{}
	for _, c := range objects {
		if c.blocked == "" {
			workspaces[c.ID] = c.public
		}
	}
	input, err := corpus.Challenge(skills, workspaces, build.Version, release)
	if err != nil {
		t.Fatal("cannot construct public challenge")
	}
	session := progbench.Session{FormatVersion: progbench.FormatVersion, Route: corpus.Route, CorpusVersion: corpus.Version,
		CorpusHash: corpus.Files.Hash(), InputHash: input.Hash(), SkillsHash: skills.Hash(), Release: release, Build: build, Source: src, Target: target}
	switch mode {
	case "prepare":
		if session.Prepare(dir, input) != nil {
			t.Fatal("cannot prepare blind handoff, require clean checkout and fresh private directory")
		}
		t.Logf("prepared %d/%d tasks, input_sha256=%s", len(workspaces), len(objects), session.InputHash)
	case "reference":
		if progbench.Export(dir, progbench.Files{}) != nil {
			t.Fatal("reference requires a fresh private directory")
		}
		dmControls(t, d, corpus, session, objects, dir)
	case "feedback", "score":
		dmEvaluate(t, d, corpus, session, objects, dir, mode == "score")
	}
}

func dmControls(t *testing.T, d *diffRun, corpus progbench.Corpus, s progbench.Session, objects []dmChallenge, dir string) {
	t.Helper()
	receipt := progbench.Controls{Session: s, Mode: "reference", Observed: time.Now().UTC()}
	for _, c := range objects {
		row := progbench.Control{ID: c.ID, Kind: c.Kind, Difficulty: c.Difficulty, Binding: c.Binding, Status: "not_evaluable", Reason: c.blocked}
		if c.blocked != "" {
			t.Logf("%s: not_evaluable (%s)", c.ID, c.blocked)
		} else if t.Run(c.ID, func(t *testing.T) { c.controls(t, d, corpus, &row) }) {
			receipt.Verified++
			receipt.Cases += row.Gate.Cases
			receipt.Rejected += len(row.Mutations)
		}
		receipt.Tasks = append(receipt.Tasks, row)
	}
	if t.Failed() || receipt.Verified == 0 {
		t.Fatal("reference checks incomplete")
	}
	if progbench.Save(filepath.Join(dir, "reference.json"), receipt) != nil {
		t.Fatal("cannot record reference")
	}
}

func dmEvaluate(t *testing.T, d *diffRun, corpus progbench.Corpus, s progbench.Session, objects []dmChallenge, dir string, final bool) {
	t.Helper()
	drafts, obs, err := corpus.Intake(dir, s, final)
	if err != nil {
		t.Fatal("changed challenge, invalid submissions, stale attempts or missing independent observer")
	}
	var rows []progbench.TaskScore
	for _, c := range objects {
		if c.blocked != "" && len(drafts[c.ID]) > 0 {
			t.Fatal(c.ID, "submission for unavailable task")
		}
		var judge progbench.Judge
		var ref progbench.Files
		if final {
			judge = c.oracle
			ref = c.manifest.Draft(c.Task, c.files.Below("reference"))
		}
		replay := func(f progbench.Files) (progbench.Gate, *difftest.Report) { return c.replay(t, d, f) }
		rows = append(rows, c.Evaluate(c.blocked, drafts[c.ID], ref, replay, judge))
	}
	summary, err := s.Finish(dir, rows, obs)
	if err != nil {
		t.Fatal("cannot record results")
	}
	if final && !summary.Complete() {
		t.Fatal("incomplete measurement or false equivalence, inspect private score.json")
	}
}

type dmCatalog struct {
	inv   inventory.Inventory
	queue triage.Triage
}

func dmSource(t *testing.T, dir string, expected progbench.Endpoint) dmCatalog {
	t.Helper()
	inv, err := inventory.Decode([]byte(readFile(t, filepath.Join(dir, workspace.InventoryFile))))
	var queue triage.Triage
	if err != nil || !inv.Complete || artifact.Decode([]byte(readFile(t, filepath.Join(dir, workspace.TriageFile))), &queue) != nil ||
		queue.InventoryHash != inv.InventoryHash || inv.Source.ProductVersion != expected.Product ||
		fmt.Sprintf("compatibility_level=%d", inv.Environment.CompatibilityLevel) != expected.Mode {
		t.Fatal("incomplete or inconsistent inventory or source profile")
	}
	return dmCatalog{inv, queue}
}

func dmChallenges(t *testing.T, d *diffRun, corpus progbench.Corpus, source, target progbench.Endpoint) []dmChallenge {
	t.Helper()
	var objects []dmChallenge
	dialect, _ := lint.For("dm8")
	catalogs := map[string]dmCatalog{}
	for _, task := range corpus.Tasks {
		expected := dmKinds[task.Kind]
		dir := filepath.Join(d.dir, d.a.Prog)
		unsupported := !slices.Contains(dialect.Kinds, expected)
		if _, ok := catalogs[dir]; !ok {
			catalogs[dir] = dmSource(t, dir, source)
		}
		inv, queue := catalogs[dir].inv, catalogs[dir].queue
		var err error
		c := dmChallenge{Task: task, manifest: corpus.Manifest, files: corpus.Files.Below(task.ID)}
		var entries []progbench.Entry
		for _, o := range inv.Objects {
			if o.Kind != expected {
				continue
			}
			e := progbench.Entry{Name: o.Schema + "." + o.Name, Kind: task.Kind}
			e.StableID = o.StableID
			if o.Trigger != nil {
				e.TableID = o.Trigger.TableID
			}
			entries = append(entries, e)
		}
		if task.Kind == "trigger" {
			schema, table, _ := strings.Cut(task.Table, ".")
			tableID := catalog.Key{Schema: schema, Kind: "table", Name: table}.ID(inv.Source)
			entries = append(entries, progbench.Entry{Name: task.Table, Kind: "table", Binding: progbench.Binding{StableID: tableID}})
		}
		if c.Binding, err = task.Resolve(entries); err != nil {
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
			c.public, c.context, err = progbench.PublicFiles(c.dir, c.StableID, corpus.ProfileID)
			if out.Code != 0 || err != nil || c.context.Platform.ProductVersion != target.Product || c.context.Platform.Mode != target.Mode {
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
	trial := artifact.SHA256([]byte(rand.Text()))
	if c.blocked != "" || len(c.manifest.Draft(c.Task, draft)) != len(draft) {
		t.Fatal(c.ID, "not eligible for replay")
	}
	a, claim, out := d.a.Next(t, "benchmark", c.StableID)
	if out.Code != 0 || claim.ID != c.StableID || a.Claim == "" {
		t.Fatal(c.ID, "claim failed", out.Code)
	}
	source := []byte(readFile(t, filepath.Join(c.dir, workspace.SourceFile)))
	in := progbench.Input{StableID: c.StableID, Kind: c.Kind, SourceHash: artifact.SHA256(source), Draft: draft}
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
		g, r, err = in.Inspect(stage, out.Code, out.Stdout, raw)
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
		var review struct {
			Status, State string
			Hash          string `json:"review_hash"`
		}
		out := d.a.CLI(t, "review", c.StableID)
		if out.Code != 0 || json.Unmarshal([]byte(out.Stdout), &review) != nil || review.Status != "review_ready" || review.State != "tested" {
			t.Fatal(c.ID, "review failed")
		}
		raw := []byte(readFile(t, filepath.Join(c.dir, workspace.ReviewFile)))
		member, err := in.Reviewed(raw, review.Hash, "DBARK_SANDBOX", r)
		if err != nil {
			t.Fatal(c.ID, "review, readback and test must describe the same draft")
		}
		g.ReviewHash = review.Hash
		if c.Kind == "trigger" {
			g.FiringHash, err = c.sealFiring(trial, member, draft, g, r)
			if err != nil {
				t.Fatal(c.ID, "trigger proof does not match current catalogs and DML")
			}
		}
	}
	return g, r
}

func (c dmChallenge) controls(t *testing.T, d *diffRun, corpus progbench.Corpus, row *progbench.Control) {
	t.Helper()
	ref := c.manifest.Draft(c.Task, c.files.Below("reference"))
	gate, report := c.replay(t, d, ref)
	if !gate.Bound(c.Kind) || c.oracle(gate, report) != "equal" {
		t.Fatal(c.ID, "invalid reference", gate.Stage, gate.Exit, gate.Reasons, gate.Findings)
	}
	t.Logf("%s: reference %d cases", c.ID, gate.Cases)
	row.Status, row.Gate, row.Mutations = "verified", &gate, map[string]progbench.Gate{}
	if split := c.files["negative/split-only.yaml"]; split != nil {
		g, r := c.replay(t, d, progbench.Combined(ref, progbench.Files{"tests/split.yaml": split}))
		if g.Stage != "test" || g.Exit != 6 || !slices.Equal(g.Reasons, []string{"multirow_dml_required"}) || r == nil ||
			len(r.Cases) != 1 || r.Cases[0].Verdict != difftest.Equal || len(r.Cases[0].Executed) != 2 ||
			r.Cases[0].Executed[0].Affected != 1 || r.Cases[0].Executed[1].Affected != 1 {
			t.Fatal(c.ID, "split-only DML must be measured and rejected", g.Stage, g.Exit, g.Reasons)
		}
		row.Negative = map[string]progbench.Gate{"split-only.yaml": g}
		t.Logf("%s: split-only rejected %v", c.ID, g.Reasons)
	}
	mutants := corpus.Mutations(c.Task)
	for _, name := range slices.Sorted(maps.Keys(mutants)) {
		g, r := c.replay(t, d, mutants[name])
		if g.Stage != "test" || g.Exit != 6 || g.Different == 0 || c.oracle(g, r) != "differ" {
			t.Fatal(c.ID, name, "invalid mutation result", g.Stage, g.Exit, g.Reasons, g.Findings)
		}
		want := map[string]string{"transaction-open.sql": "transaction_differs", "replaced-error.sql": "error_differs"}[name]
		if want != "" && !slices.Contains(g.Reasons, want) {
			t.Fatal(c.ID, name, "missing expected difference", want, g.Reasons)
		}
		t.Logf("%s: %s rejected %v", c.ID, name, g.Reasons)
		row.Mutations[name] = g
	}
}
