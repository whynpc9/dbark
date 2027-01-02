package sandbox

import (
	"errors"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func TestProcedureRequiresItsOwnKindAndSignature(t *testing.T) {
	root, g := start(t)
	j := job()
	j.Context.Target.Kind = Procedure
	j.Context.Target.Returns = nil
	j.Context.Target.Parameters[0].Mode = "inout"
	s := &server{create: func(s *server) (bool, error) { s.add(Procedure, "f"); return false, nil }}
	if _, err := g.Compile(t.Context(), s, j); !errors.Is(err, artifact.ErrInvalid) || len(s.objects) != 0 {
		t.Fatal("missing witness admitted")
	}
	j.Tables = append(j.Tables, g.TransactionTable())
	s.readback = func(r *Readback) { r.Arguments[0].Mode = "inout" }
	if r, err := g.Compile(t.Context(), s, j); err != nil || !slices.ContainsFunc(r.Findings, func(f lint.Finding) bool { return f.Code == "signature_differs" }) {
		t.Error(err, codes(r))
	}
	s.readback = func(r *Readback) { r.Returns = nil }
	if r, err := g.Compile(t.Context(), s, j); err != nil || r.Passed() {
		t.Error(err, codes(r))
	}
	s.readback = func(r *Readback) { r.Returns = nil; r.Arguments[0].Mode = "inout" }
	if r, err := g.Compile(t.Context(), s, j); err != nil || !r.Passed() {
		t.Fatal(err, codes(r))
	}
	g, err := Load(root)
	if err != nil || g.Objects["f"].Kind != Procedure {
		t.Fatal(err)
	}
	if err := g.Verify(t.Context(), s, j); err != nil {
		t.Error(err)
	}
	before := g.Inputs(j.Context)
	witness := g.Objects[g.TransactionTable().StableID]
	if fresh, err := g.Rebuild(t.Context(), s, j); err != nil || !fresh.Passed() {
		t.Fatal("rebuilding the fixture", err)
	}
	if after := g.Inputs(j.Context); after[workspace.InObject] != before[workspace.InObject] || after[workspace.InDependencies] == before[workspace.InDependencies] ||
		g.Objects[witness.StableID] != witness {
		t.Fatal("wrong physical binding")
	}
	tampered := j
	tampered.Tables = slices.Clone(j.Tables)
	tampered.Tables[0].DDL += " change"
	n := len(s.drops)
	if _, err := g.Rebuild(t.Context(), s, tampered); !errors.Is(err, ErrNotCompiled) || len(s.drops) != n {
		t.Fatal("changed DDL executed")
	}
	for i := range s.objects {
		if s.objects[i].Kind == Procedure {
			s.objects[i].Kind = Function
		}
	}
	if err := g.Verify(t.Context(), s, j); !errors.Is(err, ErrForeign) {
		t.Error(err)
	}
}
