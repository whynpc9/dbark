package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// server is an in-memory sandbox namespace. Its hooks change one answer.
type server struct {
	objects  []Physical
	next     int64
	check    error
	create   func(*server) (bool, error)
	readback func(*Readback)
	diagnose *Diagnostic
	drops    []string
}

func (s *server) Check(context.Context, Registration) error               { return s.check }
func (s *server) Objects(context.Context) ([]Physical, error)             { return slices.Clone(s.objects), nil }
func (s *server) Close() error                                            { return nil }
func (s *server) Diagnose(context.Context, Physical) (*Diagnostic, error) { return s.diagnose, nil }

func (s *server) add(kind, name string) {
	s.next++
	s.objects = append(s.objects, Physical{Name: name, Kind: kind, ID: s.next, Valid: true})
}

func (s *server) CreateTable(_ context.Context, ddl string) error {
	name := ddl[:1]
	if strings.HasPrefix(ddl, "CREATE GLOBAL TEMPORARY TABLE ") {
		name = strings.Fields(ddl)[4]
	}
	s.add(Table, name)
	return nil
}

func (s *server) Create(context.Context, string) (bool, error) {
	if s.create != nil {
		return s.create(s)
	}
	s.add(Function, "f")
	return false, nil
}

func (s *server) Drop(_ context.Context, o Physical) error {
	i := slices.IndexFunc(s.objects, func(p Physical) bool { return p.ID == o.ID && p.Name == o.Name })
	if i < 0 {
		return errors.New("dropped an unknown object")
	}
	s.objects = slices.Delete(s.objects, i, i+1)
	s.drops = append(s.drops, o.Name)
	return nil
}

func (s *server) Readback(_ context.Context, o Physical, _ string) (Readback, error) {
	r := Readback{Exists: true, Valid: o.Valid, SourceStored: true, Returns: &Argument{Type: "INT", Mode: "out"},
		Arguments: []Argument{{Name: "A", Type: "INT", Mode: "in"}}, Dependencies: []Dependency{{"BOX", "T"}}}
	if s.readback != nil {
		s.readback(&r)
	}
	return r, nil
}

func start(t *testing.T) (*workspace.Root, *Registry) {
	t.Helper()
	inv, err := inventory.Seal(inventory.Snapshot{Source: catalog.Source{Kind: "sqlserver", Database: "d", ServerFingerprint: "s"}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := workspace.Publish(filepath.Join(t.TempDir(), "prog"), inv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	if _, err := Load(r); !errors.Is(err, ErrNotAdmitted) {
		t.Fatal(err)
	}
	g, err := Register(r, Registration{ProfileID: "p", Identity: Identity{Namespace: "BOX", Settings: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	return r, g
}

func job() Job {
	return Job{File: "target.sql", SQL: []byte("create f"), Tables: []TableSpec{{"t", "T", "T ddl"}}, Context: progctx.Context{
		StableID: "f", ProfileID: "p", Relations: []progctx.Relation{{StableID: "t", Name: "T"}},
		Target: progctx.Target{Name: "f", Signature: progctx.Signature{Parameters: []progctx.Argument{{Name: "A", Type: "INT", Mode: "in"}}, Returns: &progctx.Argument{Type: "INT"}}}}}
}

func codes(r Report) string {
	var out []string
	for _, f := range r.Findings {
		out = append(out, f.Code)
	}
	return strings.Join(out, " ")
}

func TestDependenciesFollowAllTestObjects(t *testing.T) {
	obj := func(id string, deps ...string) inventory.Object {
		o := inventory.Object{StableID: id}
		for _, d := range deps {
			o.Dependencies = append(o.Dependencies, inventory.Dependency{StableID: d})
		}
		return o
	}
	// A diamond with a shared callee, a table read only by that callee,
	// and a back edge. Each reachable record counts once, in stable order.
	inv := inventory.Inventory{}
	inv.Objects = []inventory.Object{obj("a", "b", "c"), obj("b", "d"), obj("c", "d"), obj("d", "table", "a")}
	g := &Registry{Objects: map[string]Record{}}
	for _, id := range []string{"b", "c", "d", "table", "unrelated"} {
		g.Objects[id] = Record{PhysicalID: 1, Hash: "old"}
	}
	digest := func() string { return g.TestDependencies(inv.Objects[0], inv) }
	want := artifact.SHA256([]byte("b:old\nc:old\nd:old\ntable:old"))
	if got := digest(); got != want {
		t.Fatalf("dependency digest %q, want %q", got, want)
	}
	inv.Objects[0] = obj("a", "c", "b", "", "a")
	delete(g.Objects, "unrelated")
	if digest() != want {
		t.Error("order, self references or unrelated records changed the digest")
	}
	// Alias types are represented by their base type. A type has no
	// sandbox record and must not hide a change to another dependency.
	inv.Objects[3].Dependencies = append(inv.Objects[3].Dependencies, inventory.Dependency{StableID: "amount", Kind: "user_type", State: inventory.Resolved})
	if digest() != want {
		t.Error("a SQL Server alias type suppressed the dependency digest")
	}
	for _, id := range []string{"d", "table"} {
		old := g.Objects[id]
		g.Objects[id] = Record{PhysicalID: 2, Hash: "new"}
		if got := digest(); got == want || got == "" {
			t.Errorf("replacing %s was not reflected", id)
		}
		g.Objects[id] = Record{Hash: "pending"}
		if digest() != "" {
			t.Errorf("unconfirmed %s counted", id)
		}
		delete(g.Objects, id)
		if digest() != "" {
			t.Errorf("missing %s counted", id)
		}
		g.Objects[id] = old
	}
}

// CREATE succeeded in every case here. Only the catalog decides.
func TestCompileIsJudgedByReadback(t *testing.T) {
	for name, c := range map[string]struct {
		server server
		want   string
	}{
		"good":             {server{}, ""},
		"missing":          {server{readback: func(r *Readback) { *r = Readback{Valid: true} }}, "object_not_found"},
		"invalid":          {server{readback: func(r *Readback) { r.Valid = false }, diagnose: &Diagnostic{Code: "-1", Line: 3}}, "object_invalid"},
		"invalid, no help": {server{readback: func(r *Readback) { r.Valid = false }}, "object_invalid"},
		"warning only":     {server{create: func(s *server) (bool, error) { s.add(Function, "f"); return true, nil }}, "object_invalid"},
		"other type":       {server{readback: func(r *Readback) { r.Returns.Type = "BIGINT" }}, "signature_differs"},
		"no return":        {server{readback: func(r *Readback) { r.Returns = nil }}, "signature_differs"},
		"extra argument":   {server{readback: func(r *Readback) { r.Arguments = append(r.Arguments, Argument{}) }}, "signature_differs"},
		"argument mode":    {server{readback: func(r *Readback) { r.Arguments[0].Mode = "in/out" }}, "signature_differs"},
		"other text":       {server{readback: func(r *Readback) { r.SourceStored = false }}, "stored_source_differs"},
		"other table":      {server{readback: func(r *Readback) { r.Dependencies[0].Name = "X" }}, "unexpected_dependency"},
		"other namespace":  {server{readback: func(r *Readback) { r.Dependencies[0].Namespace = "APP" }}, "unexpected_dependency"},
		"nothing created":  {server{create: func(*server) (bool, error) { return false, nil }}, "object_not_created"},
		"other object":     {server{create: func(s *server) (bool, error) { s.add(Function, "F"); return false, nil }}, "object_not_created"},
		"second object":    {server{create: func(s *server) (bool, error) { s.add(Function, "f"); s.add("view", "v"); return false, nil }}, "unexpected_object"},
		"refused":          {server{create: func(*server) (bool, error) { return false, &Diagnostic{Code: "-2007", Line: 2, Column: 5} }}, "server_error_-2007"},
	} {
		t.Run(name, func(t *testing.T) {
			_, g := start(t)
			r, err := g.Compile(t.Context(), &c.server, job())
			if err != nil || codes(r) != c.want || r.Passed() != (c.want == "") {
				t.Fatalf("%v %q %s", err, codes(r), r.Status)
			}
		})
	}
}

func TestCompileTouchesOnlyItsObjects(t *testing.T) {
	root, g := start(t)
	s := &server{}
	compile := func(j Job) error {
		t.Helper()
		r, err := g.Compile(t.Context(), s, j)
		if err == nil && !r.Passed() {
			t.Fatal(codes(r))
		}
		return err
	}
	if err := compile(job()); err != nil {
		t.Fatal(err)
	}
	c := job().Context
	first := g.Inputs(c)
	if first[workspace.InObject] == "" || first[workspace.InDependencies] == "" {
		t.Fatal("no inputs", first)
	}
	if err := compile(job()); err != nil || strings.Join(s.drops, " ") != "f" {
		t.Fatal("an unchanged table must stay", s.drops, err)
	}
	second := g.Inputs(c)
	if first[workspace.InObject] == second[workspace.InObject] || first[workspace.InDependencies] != second[workspace.InDependencies] {
		t.Fatal("inputs do not follow the objects")
	}
	j := job()
	j.Tables[0].DDL = "T new ddl"
	if err := compile(j); err != nil || g.Inputs(c)[workspace.InDependencies] == second[workspace.InDependencies] {
		t.Fatal("changed table", err)
	}

	// The same name with another physical id is not ours.
	s.next++
	s.objects[slices.IndexFunc(s.objects, func(p Physical) bool { return p.Name == "f" })].ID = s.next
	before := len(s.drops)
	if err := compile(job()); !errors.Is(err, ErrForeign) || len(s.drops) != before {
		t.Fatal("replaced object", err, s.drops)
	}
	inv, err := g.Preview(t.Context(), s)
	if err != nil || len(inv.Objects) != 1 || len(inv.Unregistered) != 1 || inv.Unregistered[0].Name != "f" {
		t.Fatal(inv, err)
	}
	if _, err := Register(root, Registration{}); !errors.Is(err, ErrInUse) {
		t.Fatal("registration replaced while it owns objects", err)
	}
	wrong := inv
	wrong.Objects = []Removal{inv.Unregistered[0]}
	if err := g.Remove(t.Context(), s, wrong); err == nil || len(s.drops) != before {
		t.Fatal("removed an unregistered object")
	}
	if err := g.Remove(t.Context(), s, inv); err != nil || len(s.objects) != 1 {
		t.Fatal(err, s.objects)
	}
	if _, err := Register(root, g.Registration); err != nil {
		t.Fatal(err)
	}
}

func TestCompilePrerequisites(t *testing.T) {
	_, g := start(t)
	j := job()
	j.Routines = []RoutineSpec{{StableID: "g", Name: "g", SQLSHA256: artifact.SHA256([]byte("create g"))}}
	s := &server{}
	if _, err := g.Compile(t.Context(), s, j); !errors.Is(err, ErrDependency) {
		t.Fatal("missing routine", err)
	}
	s.add(Function, "g")
	if _, err := g.put(Record{StableID: "g", Kind: Function, Name: "g", SQLSHA256: "other", PhysicalID: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Compile(t.Context(), s, j); !errors.Is(err, ErrDependency) {
		t.Fatal("other text", err)
	}
	if _, err := g.put(Record{StableID: "g", Kind: Function, Name: "g", SQLSHA256: j.Routines[0].SQLSHA256, PhysicalID: 1}); err != nil {
		t.Fatal(err)
	}
	s.objects[0].Valid, s.diagnose = false, &Diagnostic{Code: "-1"}
	if _, err := g.Compile(t.Context(), s, j); !errors.Is(err, ErrDependency) {
		t.Fatal("broken routine", err)
	}
	s.diagnose = nil // it only had to be validated again
	if r, err := g.Compile(t.Context(), s, j); err != nil || !r.Passed() {
		t.Fatal(codes(r), err)
	}
	j.Context.ProfileID = "q"
	if _, err := g.Compile(t.Context(), s, j); err == nil {
		t.Fatal("another profile")
	}
	s.check = ErrBreached
	if _, err := g.Compile(t.Context(), s, job()); !errors.Is(err, ErrBreached) || len(s.objects) != 3 {
		t.Fatal("compiled outside of isolation", err)
	}
}

// The server may have done the work although the answer was lost.
func TestLostAnswer(t *testing.T) {
	for _, applied := range []bool{true, false} {
		root, g := start(t)
		s := &server{create: func(s *server) (bool, error) {
			if applied {
				s.add(Function, "f")
			}
			return false, errors.New("connection lost")
		}}
		if _, err := g.Compile(t.Context(), s, job()); !errors.Is(err, ErrUnknown) {
			t.Fatal(err)
		}
		if g.Inputs(job().Context)[workspace.InObject] != "" {
			t.Fatal("unconfirmed object counts as input")
		}
		g, err := Load(root) // a new process
		if err != nil {
			t.Fatal(err)
		}
		s.create = nil
		if r, err := g.Compile(t.Context(), s, job()); err != nil || !r.Passed() || len(s.objects) != 2 {
			t.Fatal(codes(r), err, s.objects)
		}
	}
}

func TestChangedRecords(t *testing.T) {
	root, g := start(t)
	if _, err := g.Compile(t.Context(), &server{}, job()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{registrationFile, objectsDir + "/f.json"} {
		path := filepath.Join(root.Dir, name)
		old, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Replace(string(old), `"run_id": "`, `"run_id": "0`, 1)
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(root); !errors.Is(err, artifact.ErrInvalid) {
			t.Error(name, err)
		}
		if err := os.WriteFile(path, old, 0600); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(root.Dir, objectsDir, "f.json")
	if err := os.Rename(record, filepath.Join(root.Dir, objectsDir, "g.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); !errors.Is(err, artifact.ErrInvalid) {
		t.Error("renamed record", err)
	}
}

// Status and lint load the registry while another agent compiles.
func TestLoadWhileRecordsChange(t *testing.T) {
	r, g := start(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 60 {
			if _, err := g.put(Record{StableID: "f", Kind: Function, Name: "f", SQLSHA256: "x", PhysicalID: int64(i)}); err != nil {
				t.Error(err)
			}
			if i%3 == 0 {
				if err := g.forget("f"); err != nil {
					t.Error(err)
				}
			}
		}
	}()
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for {
				if _, err := Load(r); err != nil {
					t.Error("a reader met a writer: ", err)
					return
				}
				select {
				case <-done:
					return
				default:
				}
			}
		})
	}
	readers.Wait()
	<-done
}
