package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func TestTriggerMetadataRequired(t *testing.T) {
	c := progctx.Context{Source: progctx.SourceInfo{Trigger: &inventory.TriggerInfo{TableID: "host", Timing: "after", Level: "statement", Events: []string{"insert", "update"}}},
		Relations: []progctx.Relation{{StableID: "host", Name: "Lines", Kind: Table}, {StableID: "audit", Name: "Audit", Kind: Table}}}
	want := TriggerDetails{Table: "Lines", Timing: "after", Level: "row", Kind: Table, Events: []string{"insert", "update"}, Enabled: true}
	deps := []Dependency{{Namespace: "BOX", Name: "Audit"}, {Namespace: "BOX", Name: "Lines"}}
	if !matchesTrigger(c, "BOX", &want, deps) {
		t.Error("row implementation rejected")
	}
	if matchesTrigger(c, "BOX", nil, deps) || matchesTrigger(c, "OTHER", &want, deps) || matchesTrigger(c, "BOX", &want, deps[:1]) {
		t.Error("missing parent binding accepted")
	}
	for _, change := range []func(*TriggerDetails){
		func(x *TriggerDetails) { x.Enabled = false },
		func(x *TriggerDetails) { x.Level = "unknown" },
		func(x *TriggerDetails) { x.Table = "Audit" },
		func(x *TriggerDetails) { x.Timing = "before" },
		func(x *TriggerDetails) { x.Kind = View },
		func(x *TriggerDetails) { x.Events = []string{"insert"} },
	} {
		got := want
		change(&got)
		if matchesTrigger(c, "BOX", &got, deps) {
			t.Error("wrong trigger binding", got)
		}
	}
	c.Source.Trigger.Timing = "instead_of"
	c.Relations[0].Kind = View
	want.Kind, want.Timing = View, "instead_of"
	if !matchesTrigger(c, "BOX", &want, deps) {
		t.Error("view binding rejected")
	}
	want.Level = "statement"
	if matchesTrigger(c, "BOX", &want, deps) {
		t.Error("statement-level INSTEAD OF accepted")
	}
}

type viewServer struct {
	server
	digest string
}

func (s *viewServer) CreateTable(ctx context.Context, ddl string) error {
	if ddl == "V ddl" {
		s.add(View, "V")
		return nil
	}
	return s.server.CreateTable(ctx, ddl)
}
func (s *viewServer) ViewFingerprint(_ context.Context, p Physical, v ViewSpec) (string, error) {
	if p.Name != "V" || p.Kind != View || v.DDL != "V ddl" || !slices.Equal(v.Tables, []string{"T"}) {
		return "", ErrDependency
	}
	return s.digest, nil
}

func TestTriggerViewCompileAndRetention(t *testing.T) {
	ctx := t.Context()
	root, g := start(t)
	j := job()
	j.Context.Target = progctx.Target{Kind: Trigger, Name: "tr"}
	j.Context.StableID = "tr"
	j.Context.Source.Trigger = &inventory.TriggerInfo{TableID: "v", Timing: "instead_of", Level: "statement", Events: []string{"insert"}}
	j.Context.Relations = append(j.Context.Relations, progctx.Relation{StableID: "v", Name: "V", Kind: View})
	j.Views = []ViewSpec{{TableSpec: TableSpec{"v", "V", "V ddl"}, Columns: []catalog.Column{{Name: "ID", Type: "int"}}, Tables: []string{"T"}}}
	s := &viewServer{digest: artifact.SHA256([]byte("first"))}
	s.create = func(s *server) (bool, error) { s.add(Trigger, "tr"); return false, nil }
	detail := TriggerDetails{Table: "V", Kind: View, Timing: "instead_of", Level: "row", Events: []string{"insert"}, Enabled: true}
	s.readback = func(r *Readback) {
		r.Trigger = &detail
		r.Returns = nil
		r.Arguments = nil
		r.Dependencies = append(r.Dependencies, Dependency{"BOX", "V"})
	}
	if _, err := g.Compile(ctx, s, j); !errors.Is(err, artifact.ErrInvalid) || len(s.objects) != 0 {
		t.Fatal("no marker")
	}
	j.Tables = append(j.Tables, g.TransactionTable())
	if r, err := g.Compile(ctx, s, j); err != nil || !r.Passed() {
		t.Fatal("view trigger compile", err, codes(r))
	}
	g, err := Load(root)
	if err != nil || g.Objects["v"].ViewFingerprint != s.digest || g.Objects["tr"].Kind != Trigger || g.Inputs(j.Context)[workspace.InDependencies] == "" {
		t.Fatal("trigger evidence", err)
	}
	if err := g.Verify(ctx, s, j); err != nil {
		t.Fatal(err)
	}
	detail.Enabled = false
	if !errors.Is(g.Verify(ctx, s, j), ErrNotCompiled) {
		t.Fatal("disabled trigger accepted")
	}
	detail.Enabled = true
	for _, change := range []func(*Job){
		func(j *Job) { j.Views = nil },
		func(j *Job) { j.Views[0].Name = "tr" },
		func(j *Job) { j.Views[0].DDL = "different" },
		func(j *Job) { j.Views[0].Tables = []string{"foreign"} },
		func(j *Job) { j.Views[0].StableID = "t" },
		func(j *Job) { j.Tables = j.Tables[:1] },
	} {
		k := j
		k.Views = slices.Clone(j.Views)
		change(&k)
		if g.Verify(ctx, s, k) == nil {
			t.Error("changed binding")
		}
	}
	s.digest = artifact.SHA256([]byte("server replaced view"))
	if !errors.Is(g.Verify(ctx, s, j), ErrNotCompiled) {
		t.Error("changed text")
	}
	if _, err := g.Compile(ctx, s, j); !errors.Is(err, ErrNotCompiled) || len(s.drops) > 0 {
		t.Fatal("changed view adopted")
	}
	r := g.Objects["v"]
	r.PhysicalID = 0
	r.ViewFingerprint = ""
	if _, err := g.put(r); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Compile(ctx, s, j); !errors.Is(err, ErrNotCompiled) || g.Inputs(j.Context)[workspace.InDependencies] != "" {
		t.Fatal("unconfirmed view adopted")
	}
	preview, err := g.Preview(ctx, s)
	if err != nil || len(preview.Objects) != 4 || preview.Objects[0].Kind != Trigger || preview.Objects[1].Kind != View {
		t.Fatal("drop order", err)
	}
	bad := preview
	bad.Objects = slices.Clone(preview.Objects)
	bad.Objects[0].Kind = Table
	if g.Remove(ctx, s, bad) == nil || len(s.drops) != 0 {
		t.Fatal("wrong drop kind")
	}
	if err := g.Remove(ctx, s, preview); err != nil || len(s.objects) != 0 {
		t.Fatal("cleanup", err)
	}
}
func TestRecordVersionBoundary(t *testing.T) {
	for k, v := range map[string]int{Table: 1, Function: 1, Procedure: 2, View: 3, Trigger: 3, "unsupported": 4} {
		for i := 0; i <= RegistryVersion+1; i++ {
			if (Record{Kind: k, FormatVersion: i}).supported() != (i >= v && i <= RegistryVersion) {
				t.Error("kind/version", k, i)
			}
		}
	}
}
