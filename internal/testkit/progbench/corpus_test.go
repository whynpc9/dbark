package progbench

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
)

func encoded(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func hash(s string) string { return artifact.SHA256([]byte(s)) }

func sampleManifest(route string) Manifest {
	task := Task{ID: "receipt", Kind: "trigger", Object: "public.audit", Table: "public.items", Difficulty: "hard"}
	if strings.HasPrefix(route, "plpgsql-") {
		task.Function = "public.write_log()"
	}
	return Manifest{FormatVersion: 1, Version: 1, Route: route, ProfileID: hash(route), Tasks: []Task{task}}
}

func TestTriggerLayouts(t *testing.T) {
	const src = "trigger_function/source.sql"
	const target = "trigger_function/target.sql"
	const mutant = "trigger_function/mutants/missing-row.sql"
	for _, tc := range []struct {
		route          string
		source, second bool
	}{
		{"tsql-to-dm8", false, false},
		{"tsql-to-obmysql", false, false},
		{"tsql-to-kingbase", false, true},
		{"plpgsql-to-dm8", true, false},
		{"plpgsql-to-obmysql", true, false},
		{"plpgsql-to-kingbase", true, true},
	} {
		t.Run(tc.route, func(t *testing.T) {
			m := sampleManifest(tc.route)
			task := m.Tasks[0]
			input := Files{"source.sql": []byte("trigger"), "task.md": []byte("instructions"),
				"reference/target.sql": []byte("reference trigger"), "reference/tests/dml.yaml": []byte("DML"),
				"mutants/bad-host.sql": []byte("wrong trigger")}
			if tc.source {
				input[src] = []byte("source function")
			}
			if tc.second {
				input["reference/"+target] = []byte("reference function")
				input[mutant] = []byte("wrong function")
			}
			load := func(f Files) (Corpus, error) {
				t.Helper()
				files := Files{"manifest.json": encoded(t, m)}
				for name, data := range f {
					files[task.ID+"/"+name] = data
				}
				dir := filepath.Join(t.TempDir(), "corpus")
				if err := Export(dir, files); err != nil {
					t.Fatal(err)
				}
				return Load(dir)
			}
			c, err := load(input)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{src, "reference/" + target, "trigger_function/extra.sql", "reference/trigger_function/extra.sql"} {
				bad := maps.Clone(input)
				if _, ok := bad[path]; ok {
					delete(bad, path)
				} else {
					bad[path] = []byte("unexpected")
				}
				if _, err := load(bad); err == nil {
					t.Fatalf("accepted missing or extra %s", path)
				}
			}
			if !tc.second {
				bad := maps.Clone(input)
				bad[mutant] = []byte("bad")
				if _, err := load(bad); err == nil {
					t.Fatal("accepted mutation of an inlined function")
				}
			}
			draft := m.Draft(task, input.Below("reference"))
			if _, ok := draft[target]; ok != tc.second {
				t.Fatal("target inferred from source")
			}
			submissions := Files{}
			for name, data := range draft {
				submissions["receipt/attempts/001/"+name] = data
			}
			if _, err := m.Split(submissions); err != nil {
				t.Fatal(err)
			}
			other := "receipt/attempts/001/" + target
			if tc.second {
				delete(submissions, other)
			} else {
				submissions[other] = []byte("extra")
			}
			if _, err := m.Split(submissions); err == nil {
				t.Fatal("accepted incomplete or extra target")
			}
			mutations := c.Mutations(task)
			if len(mutations) != 1 && !tc.second || len(mutations) != 2 && tc.second {
				t.Fatal("mutation count")
			}
			for name, wrong := range mutations {
				if wrong.SuiteHash() != draft.SuiteHash() {
					t.Fatal("suite changed")
				}
				for part, b := range draft {
					changed := part == "target.sql" && name == "bad-host.sql" || part == target && name == "trigger_function/missing-row.sql"
					if changed == (string(wrong[part]) == string(b)) {
						t.Errorf("unexpected change to %s for %s", part, name)
					}
				}
			}
		})
	}
}

func TestCatalogBinding(t *testing.T) {
	a := sampleManifest("plpgsql-to-kingbase")
	task := a.Tasks[0]
	second := task
	second.ID, second.Table, second.Function = "other", "public.more", "public.other()"
	a.Tasks = append(a.Tasks, second)
	if _, err := ParseManifest(encoded(t, a)); err != nil {
		t.Fatal(err)
	}
	entries := []Entry{
		{"public.items", "table", Binding{StableID: hash("items")}},
		{"public.more", "table", Binding{StableID: hash("more")}},
		{task.Function, "trigger_function", Binding{StableID: hash("write_log")}},
		{second.Function, "trigger_function", Binding{StableID: hash("other")}},
		{task.Object, "trigger", Binding{hash("first"), hash("items"), hash("write_log")}},
		{second.Object, "trigger", Binding{hash("second"), hash("more"), hash("other")}},
	}
	for i, q := range a.Tasks {
		got, err := q.Resolve(entries)
		if err != nil || got != entries[i+4].Binding {
			t.Fatalf("wrong host %v", err)
		}
	}
	for _, f := range []func([]Entry){
		func(e []Entry) { e[4].TableID = e[5].TableID },
		func(e []Entry) { e[4].FunctionID, e[5].FunctionID = e[5].FunctionID, e[4].FunctionID },
		func(e []Entry) { e[2].Kind = "function" },
		func(e []Entry) { e[2].Name = "public.write_log" },
		func(e []Entry) { e[4].StableID = e[2].StableID },
	} {
		bad := append([]Entry{}, entries...)
		f(bad)
		if _, err := task.Resolve(bad); err == nil {
			t.Fatal("accepted mismatched catalog edge")
		}
	}
	for _, kind := range []string{"function", "procedure"} {
		q := Task{ID: "adjust", Object: "public.adjust", Kind: kind, Difficulty: "easy"}
		overloaded := []Entry{
			{"public.adjust(x integer)", kind, Binding{StableID: hash("int")}},
			{"public.adjust(x bigint)", kind, Binding{StableID: hash("bigint")}},
		}
		if _, err := q.Resolve(overloaded); err == nil {
			t.Fatal("ambiguous display name")
		}
		if _, err := q.Resolve(overloaded[:1]); err != nil {
			t.Fatal(err)
		}
		q.Object = overloaded[1].Name
		a.Tasks = []Task{q}
		if _, err := ParseManifest(encoded(t, a)); err != nil {
			t.Fatal(err)
		}
		if got, err := q.Resolve(overloaded); err != nil || got.StableID != hash("bigint") {
			t.Fatal("wrong overload")
		}
	}
}

func TestManifestRejectsAmbiguity(t *testing.T) {
	for _, bad := range []func(*Manifest){
		func(m *Manifest) { m.Route = "tsql-to-kingbase" },
		func(m *Manifest) { m.Route = "plpgsql-to-missing" },
		func(m *Manifest) { m.Tasks[0].Table = "" },
		func(m *Manifest) { m.Tasks[0].Function = "" }, func(m *Manifest) { m.Tasks[0].Function = "public.bad" },
		func(m *Manifest) { m.Tasks[0].Function = "public.bad(x integer)" },
		func(m *Manifest) { m.Tasks[0].ID = "../x" },
		func(m *Manifest) { m.Tasks[0].Difficulty = "unknown" },
		func(m *Manifest) { m.Tasks = append(m.Tasks, m.Tasks[0]) },
		func(m *Manifest) { m.Tasks[0].Kind = "function" },
	} {
		m := sampleManifest("plpgsql-to-kingbase")
		bad(&m)
		if _, err := ParseManifest(encoded(t, m)); err == nil {
			t.Fatal("accepted invalid manifest", m)
		}
	}
	m := encoded(t, sampleManifest("tsql-to-dm8"))
	if _, err := ParseManifest(append([]byte(`{"format_version":1,`), m[1:]...)); err == nil {
		t.Fatal("duplicate key")
	}
}

func TestDMCorpus(t *testing.T) {
	dir := "../../../benchmarks/programmability/tsql-to-dm8"
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	classes := map[string]bool{}
	for _, task := range c.Tasks {
		classes[task.Kind+task.Difficulty] = true
		if len(c.Files[task.ID+"/reference/expected.json"]) == 0 {
			t.Errorf("%s: no independent expectations", task.ID)
		}
		if len(c.Mutations(task)) == 0 {
			t.Errorf("%s: no controls", task.ID)
		}
	}
	if len(classes) != 9 {
		t.Error("missing difficulty tier")
	}
	p := filepath.Join(t.TempDir(), "bad")
	if os.Mkdir(p, 0700) != nil || os.Symlink(filepath.Join(dir, "manifest.json"), filepath.Join(p, "manifest.json")) != nil {
		t.Fatal("fixture setup")
	}
	if _, err := Load(p); err == nil {
		t.Fatal("corpus followed link")
	}
}
