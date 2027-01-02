package progbench

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandoffBoundary(t *testing.T) {
	m := sampleManifest("tsql-to-dm8")
	c := Corpus{Manifest: m, Files: Files{
		"receipt/task.md":                      []byte("request"),
		"receipt/schema.sql":                   []byte("operator only"),
		"receipt/reference/target.sql":         []byte("hidden"),
		"receipt/reference/tests/private.yaml": []byte("hidden"),
		"receipt/mutants/bad.sql":              []byte("hidden"),
		"receipt/negative/split.yaml":          []byte("hidden"),
	}}
	workspace := Files{"source.sql": []byte("definition"), "outline.json": []byte("outline"), "context.json": []byte("context"),
		"meta.json": []byte("hidden"), "results/test.json": []byte("hidden"), "migration.yaml": []byte("operator only")}
	skills := Files{"skills/dbark-prog/SKILL.md": []byte("help")}
	input, err := c.Challenge(skills, map[string]Files{"receipt": workspace}, "dev", "test")
	if err != nil || len(input) != 6 {
		t.Fatal("unexpected projection", err)
	}
	for _, raw := range input {
		if strings.Contains(string(raw), "hidden") || strings.Contains(string(raw), "operator only") {
			t.Fatal("leaked private material")
		}
	}
	session := Session{FormatVersion: 1, Route: m.Route, CorpusVersion: 1, InputHash: input.Hash(), CorpusHash: c.Files.Hash(),
		Build: Build{Adapters: []string{"dm8"}, Protocols: map[string]int{"prog_test": 3}}}
	dir := filepath.Join(t.TempDir(), "run")
	if err := session.Prepare(dir, input); err != nil {
		t.Fatal(err)
	}
	if session.Prepare(dir, input) == nil {
		t.Fatal("reused run")
	}
	if _, err := os.Stat(filepath.Join(dir, "observer.json")); !os.IsNotExist(err) {
		t.Fatal("prefilled observer")
	}
	submissions := filepath.Join(dir, "submissions")
	if files, err := ReadDrop(submissions); err != nil || len(files) != 0 {
		t.Fatal("prefilled submission")
	}
	if _, _, err := c.Intake(dir, session, false); err == nil {
		t.Fatal("empty handoff")
	}
	if err := Export(filepath.Join(submissions, "receipt"), Files{"attempts/001/target.sql": []byte("candidate")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Intake(dir, session, true); err == nil {
		t.Fatal("no observer")
	}
	got, _, err := c.Intake(dir, session, false)
	if err != nil || len(got["receipt"]) != 1 {
		t.Fatal("feedback intake", err)
	}
	observer := Observer{FormatVersion: 1, Agent: "unit", Model: "test", Run: "unit-01", Isolated: true,
		SkillsLoaded: true, InputHash: session.InputHash, Human: []string{}}
	if err := Save(filepath.Join(dir, "observer.json"), observer); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Intake(dir, session, false); err == nil {
		t.Fatal("feedback after sealing")
	}
	if _, _, err := c.Intake(dir, session, true); err != nil {
		t.Fatal("sealed session must accept private replay", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "input", "TASK.md"), []byte("drift"), 0600); err != nil {
		t.Fatal(err)
	}
	if session.Check(dir) == nil {
		t.Fatal("input changed")
	}
}

func TestRestrictedDrop(t *testing.T) {
	for _, mutate := range []func(string, string) error{
		func(dir, f string) error { return os.Chmod(dir, 0755) },
		func(dir, f string) error { return os.Chmod(f, 0644) },
		func(dir, f string) error { return os.Symlink(f, filepath.Join(dir, "link")) },
		func(dir, f string) error { return os.Link(f, filepath.Join(dir, "other")) },
		func(dir, f string) error { return os.WriteFile(f, []byte("password='fake-test-only'"), 0600) },
		func(dir, f string) error { return os.WriteFile(f, make([]byte, maxFile+1), 0600) },
		func(dir, f string) error { return os.WriteFile(f, []byte{0xff}, 0600) },
	} {
		dir := filepath.Join(t.TempDir(), "drop")
		files := Files{"target.sql": []byte("draft")}
		if err := Export(dir, files); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadDrop(dir); err != nil || got.Hash() != files.Hash() {
			t.Fatal("failed clean read")
		}
		if err := mutate(dir, filepath.Join(dir, "target.sql")); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadDrop(dir); err == nil {
			t.Fatal("unsafe file accepted")
		}
	}
}

func TestCompleteAttempts(t *testing.T) {
	m := sampleManifest("tsql-to-dm8")
	prefix := "receipt/attempts/"
	draft := Files{prefix + "001/target.sql": []byte("v1"), prefix + "001/tests/v1.yaml": []byte("case")}
	for _, bad := range []string{"results/test.json", "observer.json", "attempts.json", prefix + "001/context.json", prefix + "001/tests/../x.yaml", prefix + "003/target.sql", prefix + "002/tests/x.yaml", prefix + "1/target.sql"} {
		altered := maps.Clone(draft)
		altered[bad] = []byte("disallowed")
		if _, err := m.Split(altered); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	dir := filepath.Join(t.TempDir(), "private")
	if err := Export(dir, Files{}); err != nil {
		t.Fatal(err)
	}
	first, err := m.Split(draft)
	if err != nil || first.Freeze(dir) != nil {
		t.Fatal("initial freeze")
	}
	draft[prefix+"002/target.sql"] = []byte("v2")
	second, err := m.Split(draft)
	if err != nil || second.Freeze(dir) != nil {
		t.Fatal("append")
	}
	if first.Freeze(dir) == nil || (Submissions{}).Freeze(dir) == nil {
		t.Fatal("removed prior attempts")
	}
	second["receipt"][0]["target.sql"] = []byte("edit")
	if second.Freeze(dir) == nil {
		t.Fatal("edited prior attempt")
	}
}

func TestObserver(t *testing.T) {
	m := sampleManifest("plpgsql-to-dm8")
	valid := Observer{FormatVersion: 1, Agent: "unit", Model: "unit-test", Run: "unit-01", Isolated: true, SkillsLoaded: true, InputHash: hash("unit"), Human: []string{}}
	if _, err := m.Observer(encoded(t, valid), valid.InputHash); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Observer){
		func(o *Observer) { o.Model = "unknown" },
		func(o *Observer) { o.SkillsLoaded = false },
		func(o *Observer) { o.Isolated = false },
		func(o *Observer) { o.Agent = "scripted" },
		func(o *Observer) { o.InputHash = hash("other") },
		func(o *Observer) { o.Run = "line\nnew" },
		func(o *Observer) { o.Human = []string{"invalid"} },
		func(o *Observer) { o.Human = []string{"receipt", "receipt"} },
	} {
		bad := valid
		mutate(&bad)
		if _, err := m.Observer(encoded(t, bad), valid.InputHash); err == nil {
			t.Fatal("accepted invalid observer")
		}
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded(t, valid), &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "human_interventions")
	if _, err := m.Observer(encoded(t, fields), valid.InputHash); err == nil {
		t.Fatal("inferred zero interventions")
	}
}
