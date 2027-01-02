package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

var source = catalog.Source{Kind: "sqlserver", Database: "d", ServerFingerprint: "s"}

func sample(t *testing.T, sum string, names ...string) inventory.Inventory {
	t.Helper()
	s := inventory.Snapshot{Source: source}
	for _, name := range names {
		o := inventory.Object{Schema: "dbo", Name: name, QualifiedName: "[dbo].[" + name + "]", Kind: inventory.ScalarFunction, NativeKind: "sql_scalar_function",
			Definition: inventory.Definition{State: inventory.Readable, SHA256: sum}, Fingerprint: inventory.Fingerprint{Complete: true, Features: []string{}}, Dependencies: []inventory.Dependency{}}
		o.StableID = o.Key().ID(source)
		s.Objects = append(s.Objects, o)
	}
	inv, err := inventory.Seal(s)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// start makes a run with one initialized workspace.
func start(t *testing.T) (*Root, inventory.Object) {
	t.Helper()
	r, err := Publish(filepath.Join(t.TempDir(), "prog"), sample(t, "v1", "f", "g"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	if err := r.Triaged(); err != nil {
		t.Fatal(err)
	}
	o, err := r.Find("dbo.f")
	if err != nil {
		t.Fatal(err)
	}
	if created, err := r.Init(o, draft("1")); err != nil || !created {
		t.Fatal(created, err)
	}
	return r, o
}

func draft(v string) Draft {
	return Draft{Source: []byte("source " + v), Outline: []byte("outline " + v), Context: []byte("context " + v)}
}

func TestStatesFollowTheInputs(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	all := func(change ...string) Inputs {
		in := Inputs{}
		for _, key := range []string{InSource, InOutline, InContext, InTarget, InProfile, InLintRules, InSandbox, InObject, InDependencies,
			InTests, InTestRules, InTwin, InTestDependencies} {
			in[key] = "1"
		}
		for _, key := range change {
			in[key] = "2"
		}
		return in
	}
	expect := func(in Inputs, want string) {
		t.Helper()
		if err := w.Refresh(in); err != nil {
			t.Fatal(err)
		}
		if got := string(w.State) + " " + w.Reason; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	record := func(stage string, passed bool, in Inputs) {
		t.Helper()
		if err := w.Record(stage, passed, in, stage); err != nil {
			t.Fatal(err)
		}
	}
	expect(Inputs{}, "pending no_target")
	expect(all(), "drafting lint_not_run")
	record("compile", true, all()) // never counts before lint
	expect(all(), "drafting lint_not_run")
	record("lint", false, all())
	expect(all(), "drafting lint_failed")
	record("lint", true, all())
	expect(all(), "lint_ok compile_not_run") // the earlier result is gone
	record("compile", false, all())
	expect(all(), "lint_ok compile_failed")
	record("compile", true, all())
	expect(all(), "compiled test_not_run")
	record("lint", true, all()) // the same outcome again keeps compile
	expect(all(), "compiled test_not_run")
	for _, key := range append(lintInputs, InTarget) {
		expect(all(key), "drafting "+key+"_changed")
	}
	for _, key := range []string{InSandbox, InObject, InDependencies} {
		expect(all(key), "lint_ok "+key+"_changed")
	}
	gone := all()
	delete(gone, InObject)
	expect(gone, "lint_ok object_changed")
	expect(all(), "compiled test_not_run") // evidence for exactly these inputs still holds
	record("test", false, all())
	expect(all(), "compiled test_failed")
	record("test", true, all())
	expect(all(), "tested ")
	record("compile", true, all())
	expect(all(), "tested ")
	for _, key := range []string{InTests, InTestRules, InTwin, InWaivers, InConsents, InTestDependencies, InSourceSide, InReadonlyApproval} {
		expect(all(key), "compiled "+key+"_changed")
	}
	expect(all(InObject), "lint_ok object_changed")
	record("lint", true, all(InTarget))
	expect(all(InTarget), "lint_ok compile_not_run")
	if _, err := w.Read(ResultFile("compile")); err == nil {
		t.Fatal("outdated report kept")
	}
}

func TestOversizeReportPreservesEvidence(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	in := Inputs{InTarget: "hash"}
	for _, name := range []string{"lint", "compile", "test"} {
		if err := w.Record(name, true, in, name); err != nil {
			t.Fatal(err)
		}
	}
	before := w.seal.Hash
	// Each '<' escapes to six bytes. The quotes exactly fill the limit,
	// so it is the final newline that would make this file unreadable.
	large := strings.Repeat("<", (catalog.MaxBytes-2)/6) + strings.Repeat("x", (catalog.MaxBytes-2)%6)
	if err := w.Record("test", false, in, large); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize report: %v", err)
	}
	if w.seal.Hash != before || w.State != Tested || !w.Evidence["test"].Passed {
		t.Fatal("oversize report changed the seal or current evidence")
	}
	again, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if got, err := again.Read(ResultFile("test")); err != nil || string(got) != "\"test\"\n" || again.seal.Hash != before {
		t.Fatalf("previous result lost after reopen: %v", err)
	}
}

func TestSealRejectsOversizeBatchBeforePublishing(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	before := w.seal.Hash
	files := map[string][]byte{
		SourceFile:              []byte("changed"),
		ContextFile:             nil,
		DiagnosisFile("source"): make([]byte, catalog.MaxBytes+1),
	}
	if err := w.seal.commit(files, w.Meta); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize batch: %v", err)
	}
	if w.seal.Hash != before || len(w.seal.Pending) != 0 {
		t.Fatal("oversize batch published a pending change")
	}
	again, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.seal.Hash != before {
		t.Fatal("oversize batch changed the manifest")
	}
}

func TestVerdictAndSourceOverrideEvidence(t *testing.T) {
	r, o := start(t)
	ex := r.Exclusions
	if err := ex.Add(o, "unused", "app", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.Exclude(ex); err != nil {
		t.Fatal(err)
	}
	state := func() (string, error) {
		o, err := r.Find(o.StableID)
		if err != nil {
			t.Fatal(err)
		}
		w, err := r.Workspace(o)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		if err := w.Refresh(Inputs{InTarget: "1"}); err != nil {
			t.Fatal(err)
		}
		return string(w.State), w.Workable()
	}
	var verdict *VerdictError
	if s, err := state(); s != "excluded" || !errors.As(err, &verdict) {
		t.Fatal(s, err)
	}
	// A new version of the source is a new decision.
	again, err := Publish(r.Dir, sample(t, "v2", "f", "g"))
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.Triage != nil || again.RunID != r.RunID {
		t.Fatal("old triage kept or new run")
	}
	if _, err := again.Workspace(o); !errors.Is(err, ErrNotTriaged) {
		t.Fatal(err)
	}
	if err := again.Triaged(); err != nil {
		t.Fatal(err)
	}
	r = again
	if s, err := state(); s != "pending" || !errors.Is(err, ErrStale) {
		t.Fatal(s, err)
	}
	now, _ := r.Find("dbo.f")
	if created, err := r.Init(now, draft("2")); err != nil || created {
		t.Fatal(created, err)
	}
	if s, err := state(); s != "drafting" || err != nil {
		t.Fatal(s, err)
	}
	other := sample(t, "v1", "f")
	other.Source.Database = "other"
	for i := range other.Objects {
		other.Objects[i].StableID = other.Objects[i].Key().ID(other.Source)
	}
	if other, err = inventory.Seal(other.Snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(r.Dir, other); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal("accepted another database", err)
	}
}

func TestFindNeverBuildsPaths(t *testing.T) {
	r, o := start(t)
	for _, name := range []string{"", ".", "..", "../x", "/etc", "dbo", "f", "dbo.h", strings.ToUpper(o.StableID), o.StableID[:7], o.StableID + "0", o.StableID + "/../x", "DBO.F"} {
		if _, err := r.Find(name); !errors.Is(err, ErrAmbiguous) {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{o.StableID, o.StableID[:8], "[dbo].[f]", "dbo.f"} {
		if got, err := r.Find(name); err != nil || got.StableID != o.StableID {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// A writer can stop after any single file. The next command must finish its
// work or accept it, and must still refuse content that nobody announced.
func TestInterruptedCommit(t *testing.T) {
	r, o := start(t)
	dir := filepath.Join(r.Dir, o.StableID)
	next := draft("2")
	w, err := r.open(o.StableID)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	m := w.seal.manifest
	m.Pending = map[string]string{SourceFile: artifact.SHA256(next.Source), OutlineFile: artifact.SHA256(next.Outline), ContextFile: ""}
	if err := w.seal.publish(&m); err != nil {
		t.Fatal(err)
	}
	put := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reopen := func() error {
		w, err := r.open(o.StableID)
		if err != nil {
			return err
		}
		defer w.Close()
		if !w.seal.recovered {
			t.Error("recovery not noticed")
		}
		return nil
	}
	if err := reopen(); err != nil {
		t.Fatal("no file written yet", err)
	}
	put(SourceFile, "source 2")
	if err := reopen(); err != nil {
		t.Fatal("one file written", err)
	}
	put(OutlineFile, "outline 3")
	if err := reopen(); err == nil {
		t.Fatal("accepted content that was not announced")
	}
	put(OutlineFile, "outline 2")
	if err := os.WriteFile(filepath.Join(dir, tempPrefix+"left"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if created, err := r.Init(o, next); err != nil || created {
		t.Fatal("could not finish", err)
	}
	w2, err := r.open(o.StableID)
	if err != nil || w2.seal.recovered {
		t.Fatal("manifest still pending", err)
	}
	defer w2.Close()
	if got, err := w2.Read(SourceFile); err != nil || string(got) != "source 2" {
		t.Fatal(string(got), err)
	}
}

func TestStrangersAndLinks(t *testing.T) {
	r, o := start(t)
	dir := filepath.Join(r.Dir, o.StableID)
	check := func(name string, want bool) {
		t.Helper()
		w, err := r.open(o.StableID)
		if err == nil {
			w.Close()
		}
		if (err == nil) != want {
			t.Errorf("%s: %v", name, err)
		}
	}
	for file, want := range map[string]bool{
		"notes.md": true, "provenance.json": true, "disposition.json": true, "target.sql": true, "tests/a.yaml": true, "scratch.txt": true,
		"waivers.json": false, "Waivers.json": false, "Source.sql": false, "TARGET.SQL": false, "Tests": false, "results/lint.json": false, "results/x": false,
	} {
		path := filepath.Join(dir, file)
		if _, err := os.Lstat(path); err == nil {
			continue // this file system ignores case
		}
		if err := os.WriteFile(path, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
		check(file, want)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	w, err := r.open(o.StableID)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := os.Symlink(outside, filepath.Join(dir, TargetFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Agent(TargetFile); err == nil {
		t.Error("followed a link out of the workspace")
	}
	if err := os.Remove(filepath.Join(dir, TargetFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, TargetFile), make([]byte, MaxTarget+1), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Agent(TargetFile); !errors.Is(err, ErrTooLarge) {
		t.Error("size limit", err)
	}
	if err := os.Link(filepath.Join(dir, SourceFile), filepath.Join(r.Dir, "alias")); err == nil {
		check("hard link", false)
		os.Remove(filepath.Join(r.Dir, "alias"))
	}
	if err := errors.Join(os.Rename(dir, dir+"x"), os.Symlink(dir+"x", dir)); err != nil {
		t.Fatal(err)
	}
	check("linked workspace", false)
}

func TestEveryTestFileIsAnInput(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	dir := filepath.Join(r.Dir, o.StableID, TestsDir)
	last := map[string]bool{}
	changed := func(name string, files, strangers int) {
		t.Helper()
		got, err := w.Tests()
		if err != nil || len(got.Files) != files || len(got.Strangers) != strangers || last[got.Hash] {
			t.Fatalf("%s: %v %d %v", name, err, len(got.Files), got.Strangers)
		}
		last[got.Hash] = true
		in, err := w.Gather(nil, nil)
		if err != nil || in[InTests] != got.Hash {
			t.Fatal(name, err, in)
		}
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	changed("empty", 0, 0)
	write("a.yaml", "1")
	changed("one", 1, 0)
	write("a.yaml", "2")
	changed("edited", 1, 0)
	write("b.yaml", "2")
	changed("added", 2, 0)
	write("c.yml", "x")
	changed("other name", 2, 1)
	if err := os.Mkdir(filepath.Join(dir, "d.yaml"), 0700); err != nil {
		t.Fatal(err)
	}
	changed("directory", 2, 2)
	write("big.yaml", strings.Repeat("x", MaxTarget+1))
	changed("too large", 2, 3)

	if text, err := w.Waivers(); err != nil || text != nil {
		t.Fatal(text, err)
	}
	if err := w.Waive([]byte("{}")); err != nil {
		t.Fatal(err)
	}
	if text, err := w.Waivers(); err != nil || string(text) != "{}" {
		t.Fatal(text, err)
	}
	if in, err := w.Gather(nil, nil); err != nil || in[InWaivers] == "" {
		t.Fatal(in, err)
	}
}

func TestReached(t *testing.T) {
	if !Compiled.Reached(Compiled) || !Tested.Reached(Compiled) || LintOK.Reached(Compiled) || Blocked.Reached(Pending) || Excluded.Reached(Compiled) {
		t.Fatal("state order")
	}
}
