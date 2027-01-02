package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/twin"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/testkit"
)

// queueRun is a prog directory as inspect, triage and workspace init leave
// it, made without any database. The binary under test sees ordinary files.
type queueRun struct {
	agent testkit.Agent
	dir   string // the prog directory
}

var queueSource = catalog.Source{Kind: "sqlserver", ServerFingerprint: "s", Database: "d", ProductVersion: "16", Schemas: []string{"dbo"}}

const queueProfile = "../../evidence/programmability/dm8/profile.json"

// queueObject returns a function that calls others. Names are case
// sensitive and become the target names.
func queueObject(name string, calls ...string) inventory.Object {
	value := inventory.Parameter{Ordinal: 1, Name: "@x", Type: "int", MaxBytes: 4, Precision: 10, Nullable: true, Mode: "in"}
	result := value
	result.Ordinal, result.Name, result.Mode = 0, "", "out"
	text := queueText(name, calls...)
	o := inventory.Object{Schema: "dbo", Name: name, QualifiedName: "[dbo].[" + name + "]", Kind: inventory.ScalarFunction, NativeKind: "sql_scalar_function", Language: "tsql",
		Definition: inventory.Definition{State: inventory.Readable, SHA256: artifact.SHA256([]byte(text)), Bytes: len(text)}, Session: &inventory.Session{QuotedIdentifier: true},
		Signature:   &inventory.Signature{Parameters: []inventory.Parameter{value}, Returns: &result},
		Fingerprint: inventory.Fingerprint{Complete: true, Features: []string{}}, Dependencies: []inventory.Dependency{}}
	o.StableID = o.Key().ID(queueSource)
	for _, callee := range calls {
		k := catalog.Key{Schema: "dbo", Kind: o.NativeKind, Name: callee}
		o.Dependencies = append(o.Dependencies, inventory.Dependency{Schema: "dbo", Name: callee, Kind: o.NativeKind, StableID: k.ID(queueSource),
			State: inventory.Resolved, Uses: []string{"call"}, Catalog: true, Parsed: true})
	}
	return o
}

func queueText(name string, calls ...string) string {
	expr := "@x /* NEVER_LOG_35 */"
	for _, callee := range calls {
		expr = "dbo." + callee + "(" + expr + ")"
	}
	return "CREATE FUNCTION dbo." + name + "(@x int) RETURNS int AS\nBEGIN\n  RETURN " + expr + "\nEND\n"
}

func queueTarget(name string, calls ...string) string {
	expr := "X"
	for _, callee := range calls {
		expr = `"` + callee + `"(` + expr + ")"
	}
	return `CREATE FUNCTION "` + name + `"(X INT) RETURN INT AS` + "\nBEGIN\n  RETURN " + expr + ";\nEND;\n"
}

// startQueue initializes a workspace for every object that triage leaves to
// agents. Calls maps each function to the ones that it calls.
func startQueue(t *testing.T, bin testkit.Binary, calls map[string][]string, change ...func(*inventory.Object)) *queueRun {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := t.TempDir()
	q := &queueRun{dir: filepath.Join(base, "prog")}
	s := inventory.Snapshot{Source: queueSource}
	c := catalog.Snapshot{Source: queueSource}
	texts := map[string]string{}
	for name, callees := range calls {
		o := queueObject(name, callees...)
		for _, f := range change {
			f(&o)
		}
		texts[o.StableID] = queueText(name, callees...)
		s.Objects = append(s.Objects, o)
		c.Objects = append(c.Objects, catalog.Object{Schema: o.Schema, Name: o.Name, Kind: o.NativeKind})
	}
	inv, err := inventory.Seal(s)
	must(err)
	cat, err := catalog.Seal(c)
	must(err)
	cfg, err := config.Load("../../examples/migration.yaml")
	must(err)
	report, err := profile.Read(queueProfile)
	must(err)
	p, err := plan.Build(cat, cfg, report)
	must(err)
	ddl, err := p.DDL()
	must(err)
	text, err := json.Marshal(p)
	must(err)
	must(os.Mkdir(filepath.Join(base, "plan"), 0700))
	writeFile(t, filepath.Join(base, "plan/plan.json"), text)
	writeFile(t, filepath.Join(base, "plan/ddl.sql"), ddl)

	root, err := workspace.Publish(q.dir, inv)
	must(err)
	defer root.Close()
	must(root.Triaged())
	must(root.Bind(filepath.Join(base, "plan/plan.json"), p.PlanHash, queueProfile))
	for _, item := range root.Triage.Items {
		if item.Verdict == triage.Eligible {
			o, _ := inv.Find(item.StableID)
			// The first command derives outline and context again.
			_, err := root.Init(o, workspace.Draft{Source: []byte(texts[o.StableID]), Outline: []byte("{}"), Context: []byte("{}")})
			must(err)
		}
	}
	q.agent = testkit.Agent{Binary: bin, Dir: base, Prog: "prog", Check: func(t testing.TB, out testkit.Output) {
		if strings.Contains(out.Stdout+out.Stderr, progMarker) || strings.Contains(out.Stdout+out.Stderr, "RETURN X") {
			t.Error("SQL text in output")
		}
	}}
	return q
}

type queueAnswer struct {
	Status, State, Reason string
	ID                    string `json:"stable_id"`
	Name                  string `json:"qualified_name"`
	Claim                 string
	ClaimID               string         `json:"claim_id"`
	Gate                  string         `json:"next_gate"`
	Continue              string         `json:"next_command"`
	Queue                 any            `json:"queue"`
	States                map[string]int `json:"states"`
	WaitingFor            []string       `json:"waiting_for"`
	Holder                workspace.Holder
	Resource              string
	Claims                []struct {
		ID, Name string
		StableID string `json:"stable_id"`
		ClaimID  string `json:"claim_id"`
		Release  string `json:"release_command"`
	}
	Items   []queueAnswer
	Omitted int `json:"items_omitted"`
	Next    struct{ Action, Command string }
}

func (q *queueRun) ask(t *testing.T, code int, args ...string) queueAnswer {
	t.Helper()
	out := q.agent.CLI(t, args...)
	var a queueAnswer
	if out.Code != code || out.Stdout != "" && json.Unmarshal([]byte(out.Stdout), &a) != nil {
		t.Fatalf("prog %v: want exit %d, got %+v", args, code, out)
	}
	return a
}

func (q *queueRun) count(t *testing.T, place string) int {
	t.Helper()
	m, _ := q.ask(t, 0, "status").Queue.(map[string]any)
	n, _ := m[place].(float64)
	return int(n)
}

// compiled records what a successful compile would leave behind: the object
// in the sandbox registry and the evidence for exactly the current inputs.
func (q *queueRun) compiled(t *testing.T, name, token string, calls ...string) {
	t.Helper()
	q.passed(t, workspace.Compiled, name, token, calls...)
}

// tested adds the evidence of a passing suite, which ends the agent's work.
func (q *queueRun) tested(t *testing.T, name, token string, calls ...string) {
	t.Helper()
	q.passed(t, workspace.Tested, name, token, calls...)
}

func (q *queueRun) passed(t *testing.T, want workspace.State, name, token string, calls ...string) {
	t.Helper()
	root, err := workspace.Open(q.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	registry, err := sandbox.Load(root)
	if err != nil {
		if registry, err = sandbox.Register(root, sandbox.Registration{ProfileID: root.ProfileID, Identity: sandbox.Identity{Namespace: "BOX", Settings: map[string]string{}}}); err != nil {
			t.Fatal(err)
		}
	}
	o, err := root.Find("dbo." + name)
	if err != nil {
		t.Fatal(err)
	}
	sql := queueTarget(name, calls...)
	r := sandbox.Record{FormatVersion: sandbox.RegistryVersion, RunID: root.RunID, Sandbox: registry.Hash, StableID: o.StableID, Kind: sandbox.Function, Name: name,
		SQLSHA256: artifact.SHA256([]byte(sql)), PhysicalID: time.Now().UnixNano()}
	r.Hash, _ = artifact.Hash(r)
	text, _ := json.MarshalIndent(r, "", "  ")
	writeFile(t, filepath.Join(q.dir, "sandbox/objects", o.StableID+".json"), append(text, '\n'))
	writeFile(t, filepath.Join(q.dir, o.StableID, "target.sql"), []byte(sql))
	args := []string{"lint", "dbo." + name}
	if token != "" {
		args = append(args, "--claim", token)
	}
	q.ask(t, 0, args...)
	w, err := root.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	var report struct{ Inputs workspace.Inputs }
	if json.Unmarshal([]byte(readFile(t, filepath.Join(q.dir, o.StableID, "results/lint.json"))), &report) != nil {
		t.Fatal("lint report")
	}
	for _, g := range workspace.Stages[1:] {
		if !want.Reached(g.State) {
			break
		}
		if err := w.Record(g.Name, true, report.Inputs, map[string]string{"status": string(g.State)}); err != nil {
			t.Fatal(err)
		}
	}
	if w.State != want {
		t.Fatal(w.State, w.Reason)
	}
}

func TestProgQueueHandsOutTheWorkInOrder(t *testing.T) {
	q := startQueue(t, testkit.Build(t, "dbark"), map[string][]string{"base": nil, "mid": {"base"}, "top": {"mid", "base"}, "zero": nil})
	first := q.ask(t, 0, "next", "--as", "agent-1")
	if first.Name != "[dbo].[base]" || first.Status != "claimed" || first.Claim == "" || first.Gate != "lint" || !strings.HasPrefix(first.Continue, "dbark prog context "+first.ID) {
		t.Fatalf("first %+v", first)
	}
	if second := q.ask(t, 0, "next", "--as", "agent-2"); second.Name != "[dbo].[zero]" {
		t.Fatalf("a caller was handed out before its callee: %+v", second)
	}
	if none := q.ask(t, 4, "next"); none.Status != "queue_waiting" {
		t.Fatalf("%+v", none)
	}
	if got := q.ask(t, 3, "next", "dbo.mid"); got.Status != "not_available" || got.Queue != "waiting" || !slices.Equal(got.WaitingFor, []string{first.ID}) {
		t.Fatalf("%+v", got)
	}

	// Writers need the token. Reading the context does not.
	q.agent.Write(t, "dbo.base", "target.sql", queueTarget("base"))
	if got := q.ask(t, 3, "lint", "dbo.base"); got.Status != "claimed_by_other" || got.Holder.Name != "agent-1" {
		t.Fatalf("%+v", got)
	}
	q.ask(t, 3, "lint", "dbo.base", "--claim", "WRONG")
	if got := q.ask(t, 0, "lint", "dbo.base", "--claim", first.Claim); got.State != "lint_ok" {
		t.Fatalf("%+v", got)
	}
	if none := q.ask(t, 4, "next"); none.Status != "queue_waiting" {
		t.Fatal("lint_ok is not enough for a caller", none)
	}
	q.compiled(t, "base", first.Claim)
	mid := q.ask(t, 0, "next")
	if mid.Name != "[dbo].[mid]" {
		t.Fatalf("%+v", mid)
	}
	q.compiled(t, "mid", mid.Claim, "base")
	q.ask(t, 0, "release", "dbo.mid", "--claim", mid.Claim)

	// The stored state of base still says compiled. Its input does not.
	appendTo(t, filepath.Join(q.dir, first.ID, "target.sql"), "-- x\n")
	if meta := readFile(t, filepath.Join(q.dir, first.ID, "meta.json")); !strings.Contains(meta, `"state": "compiled"`) {
		t.Fatal("the stored state was expected to be outdated")
	}
	if got := q.ask(t, 3, "next", "dbo.top"); got.Queue != "waiting" || !slices.Equal(got.WaitingFor, []string{first.ID}) {
		t.Fatalf("outdated callee accepted: %+v", got)
	}
	q.compiled(t, "base", first.Claim)
	// A new callee makes mid outdated, so mid comes back before top.
	if got := q.ask(t, 0, "next"); got.Name != "[dbo].[mid]" || got.State != "lint_ok" || got.Reason != "dependencies_changed" || got.Gate != "compile" ||
		got.Continue != "dbark prog compile "+got.ID+" --config FILE --claim "+got.Claim {
		t.Fatalf("%+v", got)
	}
}

func TestProgQueueConfirmsAgainstTheLatestCompile(t *testing.T) {
	q := startQueue(t, testkit.Build(t, "dbark"), map[string][]string{"a": nil, "b": {"a"}})
	root, err := workspace.Open(q.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := sandbox.Register(root, sandbox.Registration{ProfileID: root.ProfileID, Identity: sandbox.Identity{Namespace: "BOX", Settings: map[string]string{}}}); err != nil {
		t.Fatal(err)
	}
	got := q.nextAfter(t, func() { q.compiled(t, "a", "") })
	if gate, more := workspace.Compiled.NextGate(); more {
		if got.State != "compiled" || got.Gate != gate.Name {
			t.Errorf("expected the gate after compile, got %s (%s)", got.Gate, got.Reason)
		}
	} else if got.Name != "[dbo].[b]" {
		t.Errorf("expected the newly unblocked caller, got %s: %s (%s)", got.Status, got.Name, got.Reason)
	}
}

func TestProgQueueRechecksCompletedCallers(t *testing.T) {
	q := startQueue(t, testkit.Build(t, "dbark"), map[string][]string{"a": nil, "b": {"a"}})
	q.tested(t, "a", "")
	q.tested(t, "b", "", "a")
	if got := q.ask(t, 0, "next"); got.Status != "queue_done" {
		t.Fatalf("expected a finished queue before recompilation, got %+v", got)
	}
	// The registry may still change during the final scan. With a compile
	// in progress next must not declare the queue finished, even if the
	// on-disk evidence still describes a fully compiled queue.
	root, err := workspace.Open(q.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	set, err := locks.Open(root.FS())
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	if err := set.Acquire(t.Context(), locks.Sandbox, locks.Exclusive, 0, nil); err != nil {
		t.Fatal(err)
	}
	if got := q.ask(t, 4, "next", "--wait", "0s"); got.Status != "queue_waiting" {
		t.Fatalf("reported a final result while a writer held the sandbox: %+v", got)
	}
	set.Release(locks.Sandbox)
	got := q.nextAfter(t, func() { q.tested(t, "a", "") })
	if got.Status != "claimed" || got.Name != "[dbo].[b]" || got.State != "lint_ok" || got.Reason != "dependencies_changed" || got.Gate != "compile" {
		t.Fatalf("expected to recompile the caller, got %+v", got)
	}
}

func TestProgQueueRechecksTransitiveTestDependencies(t *testing.T) {
	bin := testkit.Build(t, "dbark")
	for _, alias := range []string{"none", "a", "b", "c"} {
		t.Run("alias_on_"+alias, func(t *testing.T) {
			q := startQueue(t, bin, map[string][]string{"a": {"b"}, "b": {"c"}, "c": nil, "unrelated": nil}, func(o *inventory.Object) {
				if o.Name == alias {
					key := catalog.Key{Schema: "dbo", Kind: "user_type", Name: "amount"}
					o.Dependencies = append(o.Dependencies, inventory.Dependency{Schema: key.Schema, Name: key.Name, Kind: key.Kind,
						StableID: key.ID(queueSource), State: inventory.Resolved, Uses: []string{"type"}, Catalog: true, Parsed: true})
				}
			})
			q.checkChangedLeaf(t)
		})
	}
}

func (q *queueRun) checkChangedLeaf(t *testing.T) {
	t.Helper()
	q.tested(t, "c", "")
	q.tested(t, "b", "", "c")
	q.tested(t, "a", "", "b")
	q.tested(t, "unrelated", "")
	q.tested(t, "unrelated", "")
	if got := q.ask(t, 0, "next"); got.Status != "queue_done" {
		t.Fatalf("an unrelated compile invalidated the queue: %+v", got)
	}

	// No new record for b yet. A still has its original direct callee,
	// but a fresh test of a would now execute a different physical c.
	q.tested(t, "c", "")
	if got := q.ask(t, 0, "status", "dbo.a").Items[0]; got.State != "compiled" || got.Reason != "test_dependencies_changed" || got.Queue != "waiting" {
		t.Errorf("indirect caller: %+v", got)
	}
	if got := q.ask(t, 0, "next"); got.Name != "[dbo].[b]" || got.Gate != "compile" || got.Reason != "dependencies_changed" {
		t.Fatalf("direct caller: %+v", got)
	}

	// A real sandbox object, unlike an alias, must have a confirmed record.
	// Fail before using the sandbox account when a transitive record is gone.
	if err := os.Remove(filepath.Join(q.dir, "sandbox/objects", queueObject("c").StableID+".json")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(q.agent.Dir, "sandbox.yaml"), []byte(sandboxOnly))
	out := q.agent.CLI(t, "test", "dbo.a", "--config", "sandbox.yaml", "--side", "target")
	if out.Code != 3 || !strings.Contains(out.Stderr, sandbox.ErrNotCompiled.Error()) {
		t.Fatalf("missing indirect object: %+v", out)
	}
}

// What a test run depends on counts for the queue as well, although only
// next and status look at it and neither writes anything down.
func TestProgQueueFollowsTheTestInputs(t *testing.T) {
	q := startQueue(t, testkit.Build(t, "dbark"), map[string][]string{"a": nil, "b": nil})
	writeFile(t, filepath.Join(q.agent.Dir, "sandbox.yaml"), []byte(sandboxOnly))
	q.tested(t, "a", "")
	q.tested(t, "b", "")
	root, err := workspace.Open(q.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	o, err := root.Find("dbo.b")
	if err != nil {
		t.Fatal(err)
	}
	for reason, change := range map[string]func(){
		"tests_changed": func() { q.agent.Write(t, "dbo.b", "tests/cases.yaml", "# "+time.Now().String()) },
		"waivers_changed": func() {
			w, err := root.Workspace(o)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			if err := w.Waive([]byte("{}")); err != nil {
				t.Fatal(err)
			}
		},
		"twin_changed": func() {
			r := twin.Registration{FormatVersion: twin.RegistrationVersion, RunID: root.RunID, Twin: twin.Identity{Database: "other"}}
			r.Hash, _ = artifact.Hash(r)
			text, _ := json.Marshal(r)
			path := filepath.Join(q.dir, "twin")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(path, "registration.json"), text)
		},
	} {
		if got := q.ask(t, 0, "next"); got.Status != "queue_done" {
			t.Fatalf("%s: %+v", reason, got)
		}
		change()
		s := q.ask(t, 0, "status", "dbo.b")
		if s.Items[0].State != "compiled" || s.Items[0].Reason != reason || s.Items[0].Queue != "ready" {
			t.Fatalf("%s: %+v", reason, s)
		}
		if reason == "twin_changed" { // which everything depends on
			got := q.ask(t, 0, "next")
			if got.Name != "[dbo].[a]" || got.Reason != reason {
				t.Fatalf("%+v", got)
			}
			q.tested(t, "a", got.Claim)
			q.ask(t, 0, "release", got.ID, "--claim", got.Claim)
		}
		got := q.ask(t, 0, "next", "dbo.b")
		if got.ID != o.StableID || got.Gate != "test" || got.Continue != "dbark prog test "+got.ID+" --config FILE --claim "+got.Claim {
			t.Fatalf("%s: %+v", reason, got)
		}
		// The gate belongs to the holder, like every other one.
		if other := q.ask(t, 3, "test", o.StableID, "--config", "sandbox.yaml"); other.Status != "claimed_by_other" {
			t.Fatalf("%+v", other)
		}
		q.tested(t, "b", got.Claim)
		q.ask(t, 0, "release", o.StableID, "--claim", got.Claim)
	}
}

func TestProgQueueRechecksReleasedClaims(t *testing.T) {
	q := startQueue(t, testkit.Build(t, "dbark"), map[string][]string{"a": nil})
	first := q.ask(t, 0, "next")
	got := q.nextAfter(t, func() { q.ask(t, 0, "release", first.ID, "--claim", first.Claim) })
	if got.Status != "claimed" || got.ID != first.ID || got.ClaimID == first.ClaimID {
		t.Fatalf("expected to claim the released object, got %+v", got)
	}
}

// Hold next at the queue lock until another command has changed the queue.
func (q *queueRun) nextAfter(t *testing.T, change func()) queueAnswer {
	t.Helper()
	root, err := workspace.Open(q.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	set, err := locks.Open(root.FS())
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	if err := set.Acquire(t.Context(), locks.Queue, locks.Exclusive, 0, nil); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, string(q.agent.Binary), "prog", "next", "--dir", q.dir, "--json")
	var out bytes.Buffer
	cmd.Stdout = &out
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			cmd.Wait()
		}
	}()
	if line, err := bufio.NewReader(stderr).ReadString('\n'); err != nil || !strings.Contains(line, "waiting for another dbark command") {
		t.Fatalf("next did not wait: %q %v", line, err)
	}
	change()
	set.Release(locks.Queue)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("next: %v, got %s", err, out.Bytes())
	}
	var got queueAnswer
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// Real processes race for the same objects, over and over.
func TestProgQueueRace(t *testing.T) {
	const objects, agents = 24, 32
	calls := map[string][]string{"last": {"f00"}}
	for i := range objects {
		calls[fmt.Sprintf("f%02d", i)] = nil
	}
	q := startQueue(t, testkit.Build(t, "dbark"), calls)
	var mu sync.Mutex
	got := map[string]queueAnswer{}
	var wg sync.WaitGroup
	for n := range agents {
		wg.Go(func() {
			for {
				a := q.agent.CLI(t, "next", "--as", fmt.Sprint("agent-", n))
				var r queueAnswer
				if a.Code == 4 && strings.Contains(a.Stdout, "queue_waiting") {
					return
				}
				if a.Code != 0 || json.Unmarshal([]byte(a.Stdout), &r) != nil {
					t.Errorf("agent %d: %+v", n, a)
					return
				}
				mu.Lock()
				if old, ok := got[r.ID]; ok {
					t.Errorf("%s was handed to %s and %d", r.Name, old.Claim, n)
				}
				got[r.ID] = r
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(got) != objects {
		t.Fatalf("%d of %d objects handed out", len(got), objects)
	}
	for _, r := range got {
		if r.Name == "[dbo].[last]" {
			t.Fatal("the caller of an unfinished object was handed out")
		}
	}

	// Everything that can happen at once, on a few objects.
	var ids []string
	for id := range got {
		ids = append(ids, id)
	}
	for i := range 64 {
		r := got[ids[i%3]]
		wg.Go(func() {
			args := [][]string{{"lint", r.ID, "--claim", r.Claim}, {"context", r.ID}, {"status"}, {"triage"}, {"status", "--limit", "1"}, {"lint", r.ID}}[i%6]
			want := []int{6, 0, 0, 0, 0, 3}[i%6]
			if out := q.agent.CLI(t, args...); out.Code != want {
				t.Errorf("prog %v: %+v", args, out)
			}
		})
	}
	wg.Wait()
}

func TestProgQueueResumesAfterACrash(t *testing.T) {
	q := startQueue(t, testkit.Build(t, "dbark"), map[string][]string{"a": nil, "b": {"a"}})
	held := q.ask(t, 0, "next", "--as", "crashed")
	q.agent.Write(t, "dbo.a", "target.sql", "half a dr")
	q.ask(t, 6, "lint", "dbo.a", "--claim", held.Claim)

	// The session is gone, and its token with it. A new one knows nothing.
	s := q.ask(t, 0, "status")
	if len(s.Claims) != 1 || s.Claims[0].StableID != held.ID || s.Claims[0].Name != "crashed" || s.States["drafting"] != 1 || s.Next.Action != "wait" ||
		s.Items[0].ID != held.ID || s.Items[0].Reason != "lint_failed" || s.Items[1].Queue != "waiting" || s.Items[1].WaitingFor[0] != held.ID {
		t.Fatalf("status %+v", s)
	}
	if out := q.agent.CLI(t, "status"); strings.Contains(out.Stdout, held.Claim) {
		t.Fatal("status shows a token")
	}
	q.ask(t, 3, "release", "dbo.a", "--force", "0000000000000000")
	q.ask(t, 2, "release", "dbo.a")
	// The suggested command is complete.
	args := strings.Fields(strings.TrimPrefix(s.Claims[0].Release, "dbark prog "))
	if got := q.ask(t, 0, args...); got.Status != "released" || got.Holder.Name != "crashed" {
		t.Fatalf("%+v", got)
	}
	// The old agent wakes up. It must notice.
	if got := q.ask(t, 3, "lint", "dbo.a", "--claim", held.Claim); got.Status != "claim_not_active" {
		t.Fatalf("%+v", got)
	}
	again := q.ask(t, 0, "next")
	if again.ID != held.ID || again.Reason != "lint_failed" || !strings.HasPrefix(again.Continue, "dbark prog lint ") {
		t.Fatalf("%+v", again)
	}
	q.ask(t, 3, "release", "dbo.a", "--claim", held.Claim) // not its claim any more
	if got := q.ask(t, 3, "lint", "dbo.a", "--claim", held.Claim); got.Status != "claimed_by_other" {
		t.Fatalf("%+v", got)
	}
	q.tested(t, "a", again.Claim)
	q.ask(t, 0, "release", "dbo.a", "--claim", again.Claim)
	b := q.ask(t, 0, "next")
	q.tested(t, "b", b.Claim, "a")
	if s := q.ask(t, 0, "status"); s.Next.Action != "done" || s.States["tested"] != 2 || len(s.Claims) != 1 {
		t.Fatalf("%+v", s)
	}
	if got := q.ask(t, 0, "next"); got.Status != "queue_done" {
		t.Fatalf("%+v", got)
	}
}

// sandboxOnly is a configuration without a single usable credential.
const sandboxOnly = `format_version: 1
source: {kind: sqlserver, dsn_env: NONE, schemas: [dbo]}
target: {kind: dm8, dsn_env: NONE, namespace: DBARK_PROBE, profile_file: profile.json}
security: {encryption_key_env: NONE}
` + progAccounts + "  twin: {dsn_env: NONE}\n"

// A killed process must not leave anything locked, and a living one must
// keep others out for no longer than they want to wait.
func TestProgLocksFollowTheProcess(t *testing.T) {
	if name := os.Getenv("DBARK_TEST_HOLD"); name != "" {
		root, err := artifact.PrivateRoot(os.Getenv("DBARK_TEST_DIR"), false)
		if err != nil {
			t.Fatal(err)
		}
		set, err := locks.Open(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := set.Acquire(t.Context(), name, locks.Exclusive, 0, nil); err != nil {
			t.Fatal(err)
		}
		fmt.Println("holding")
		time.Sleep(time.Minute)
		return
	}
	q := startQueue(t, testkit.Build(t, "dbark"), map[string][]string{"a": nil})
	id := q.ask(t, 0, "status").Items[0].ID
	writeFile(t, filepath.Join(q.agent.Dir, "sandbox.yaml"), []byte(sandboxOnly))
	for name, commands := range map[string][][]string{
		"root":          {{"triage"}, {"lint", id}, {"status"}, {"next"}},
		"queue":         {{"next"}},
		locks.Sandbox:   {{"compile", id, "--config", "sandbox.yaml"}, {"test", id, "--config", "sandbox.yaml"}, {"sandbox", "cleanup", "--config", "sandbox.yaml"}},
		id:              {{"lint", id}, {"context", id}, {"next", id}},
		"unrelated":     nil,
		"unrelated_two": nil,
	} {
		holder := exec.Command(os.Args[0], "-test.run=^TestProgLocksFollowTheProcess$", "-test.v")
		holder.Env = append(os.Environ(), "DBARK_TEST_HOLD="+name, "DBARK_TEST_DIR="+q.dir)
		pipe, err := holder.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := holder.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { holder.Process.Kill() })
		buffer, seen := make([]byte, 1024), ""
		for !strings.Contains(seen, "holding") {
			n, err := pipe.Read(buffer)
			if seen += string(buffer[:n]); err != nil {
				t.Fatal("holder", seen, err)
			}
		}
		for _, args := range commands {
			start := time.Now()
			if got := q.ask(t, 4, append(args, "--wait", "150ms")...); got.Status != "busy" || got.Resource != name && name != "root" {
				t.Errorf("%s %v: %+v", name, args, got)
			}
			if took := time.Since(start); took < 150*time.Millisecond || took > 20*time.Second {
				t.Errorf("%v waited %s", args, took)
			}
		}
		if len(commands) == 0 {
			q.ask(t, 0, "status", "--wait", "0")
		}
		if name == locks.Sandbox {
			// Compiling elsewhere must not stop claims of independent work.
			got := q.ask(t, 0, "next", "--wait", "0")
			if got.Status != "claimed" || got.ID != id {
				t.Fatalf("expected independent work during a compile: %+v", got)
			}
			q.ask(t, 0, "release", id, "--claim", got.Claim)
		}
		// A waiting command goes on as soon as the holder is killed.
		if len(commands) > 0 && name != locks.Sandbox {
			done := make(chan testkit.Output, 1)
			go func() { done <- q.agent.CLI(t, append(slices.Clone(commands[0]), "--wait", "60s")...) }()
			time.Sleep(100 * time.Millisecond)
			holder.Process.Kill()
			if out := <-done; out.Code == 4 {
				t.Errorf("%s stayed locked: %+v", name, out)
			} else if !strings.Contains(out.Stderr, "waiting for another dbark command") {
				t.Log("the holder ended before the command had to wait")
			}
			if name == "queue" { // it got the object
				s := q.ask(t, 0, "status")
				q.ask(t, 0, "release", id, "--force", s.Claims[0].ClaimID)
			}
		}
		holder.Process.Kill()
		holder.Wait()
	}
	if runtime.GOOS != "windows" {
		// A lock directory that leads elsewhere is refused, not followed.
		if err := os.Rename(filepath.Join(q.dir, "locks"), filepath.Join(q.agent.Dir, "elsewhere")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../elsewhere", filepath.Join(q.dir, "locks")); err != nil {
			t.Fatal(err)
		}
		q.ask(t, 7, "status")
	}
}

func TestProgQueueKeepsWhatNobodyCanCompile(t *testing.T) {
	change := func(o *inventory.Object) {
		switch o.Name {
		case "tvf":
			o.Kind = inventory.TableFunction
		case "dynamic":
			o.Fingerprint.Features = []string{"dynamic_sql"}
		case "clr":
			o.Fingerprint.Features = []string{"clr"}
		}
	}
	q := startQueue(t, testkit.Build(t, "dbark"), map[string][]string{"tvf": nil, "dynamic": nil, "clr": nil, "uses_clr": {"clr"}, "uses_dynamic": {"dynamic"},
		"ring1": {"ring2"}, "ring2": {"ring1"}, "gone": nil, "uses_gone": {"gone"}}, change)
	root, err := workspace.Open(q.dir)
	if err != nil {
		t.Fatal(err)
	}
	o, _ := root.Find("dbo.gone")
	ex := root.Exclusions
	if err := ex.Add(o, "unused", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := root.Exclude(ex); err != nil {
		t.Fatal(err)
	}
	root.Close()
	if got := q.ask(t, 3, "next"); got.Status != "queue_blocked" {
		t.Fatalf("%+v", got)
	}
	s := q.ask(t, 0, "status")
	want := map[string]string{"tvf": "blocked", "dynamic": "human", "clr": "blocked", "uses_clr": "blocked", "uses_dynamic": "waiting", "ring1": "human", "ring2": "human", "gone": "excluded", "uses_gone": "blocked"}
	for _, i := range s.Items {
		name := strings.TrimSuffix(strings.TrimPrefix(i.Name, "[dbo].["), "]")
		if i.Queue != want[name] {
			t.Errorf("%s: %v, want %s", name, i.Queue, want[name])
		}
	}
	if len(s.Items) != len(want) || s.Next.Action != "operator" {
		t.Fatalf("%+v", s)
	}
	q.ask(t, 3, "next", "dbo.uses_gone")

	// Damage to one object is reported and hides nothing else.
	writeFile(t, filepath.Join(q.dir, s.Items[0].ID, "meta.json"), []byte("{}"))
	if got := q.ask(t, 7, "status", "--limit", "1"); got.Items[0].Queue != "invalid" || got.Omitted != len(want)-1 {
		t.Fatalf("%+v", got)
	}
}

// Wrong or missing prerequisites of --side end before any connection.
func TestProgTestSides(t *testing.T) {
	q := startQueue(t, testkit.Build(t, "dbark"), map[string][]string{"a": nil})
	writeFile(t, filepath.Join(q.agent.Dir, "sandbox.yaml"), []byte(sandboxOnly))
	test := func(args ...string) testkit.Output {
		return q.agent.CLI(t, append([]string{"test", "dbo.a", "--config", "sandbox.yaml"}, args...)...)
	}
	for _, side := range []string{"", "left", "Source", "both ", "source,target"} {
		if out := test("--side", side); out.Code != 2 || out.Stdout != "" || !strings.Contains(out.Stderr, "--side must be") {
			t.Errorf("%q: %+v", side, out)
		}
	}
	if out := test("--side", "source"); out.Code != 3 || !strings.Contains(out.Stderr, "prog twin init") {
		t.Errorf("source without a twin: %+v", out)
	}
	q.tested(t, "a", "")
	id := q.ask(t, 0, "status").Items[0].ID
	if out := test("--side", "target"); out.Code == 0 || strings.Contains(out.Stderr, "twin") {
		t.Errorf("the target asks for the twin: %+v", out)
	}
	if out := test("--side", "source"); out.Code != 3 || !strings.Contains(out.Stderr, "prog twin init") {
		t.Errorf("%+v", out)
	}
	if s := q.ask(t, 0, "status"); s.Items[0].State != "tested" {
		t.Errorf("a refused diagnosis changed the state: %+v", s.Items[0])
	}
	if _, err := os.Stat(filepath.Join(q.dir, id, "results/diagnosis_source.json")); !os.IsNotExist(err) {
		t.Error("a refused diagnosis left a report", err)
	}
}
