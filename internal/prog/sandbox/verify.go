package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/progctx"
)

// ErrNotCompiled means that the sandbox no longer holds what compile proved.
var ErrNotCompiled = errors.New("the sandbox does not hold this compiled object. Run prog compile again")

// Verify proves that a job is still what the sandbox runs: the same server,
// an intact isolation, no foreign object, and for the object and each routine
// the recorded physical object with the exact text and a valid state. It
// changes nothing, so it can run before and after a test.
func (g *Registry) Verify(ctx context.Context, t Target, j Job) error {
	if j.Context.ProfileID != g.ProfileID || !g.validTables(j, true) {
		return artifact.ErrInvalid
	}
	if err := t.Check(ctx, g.Registration); err != nil {
		return err
	}
	list, err := t.Objects(ctx)
	if err != nil {
		return err
	}
	live := map[string]Physical{}
	for _, p := range list {
		id := ""
		for _, o := range g.Objects {
			if o.Name == p.Name && o.Kind == p.Kind && o.PhysicalID == p.ID {
				id = o.StableID
			}
		}
		if id == "" {
			return ErrForeign
		}
		live[id] = p
	}
	check := func(c progctx.Context, sql []byte) error {
		p, ok := live[c.StableID]
		if o := g.Objects[c.StableID]; !ok || !p.Valid || p.Kind != routineKind(c) || p.Name != c.Target.Name || o.SQLSHA256 != artifact.SHA256(sql) {
			return ErrNotCompiled
		}
		back, err := t.Readback(ctx, p, string(sql))
		if err != nil {
			return err
		}
		if !back.Valid || len(judge(c, g.Identity.Namespace, back)) > 0 {
			return ErrNotCompiled
		}
		return nil
	}
	if err := check(j.Context, j.SQL); err != nil {
		return err
	}
	for _, r := range j.Routines {
		if err := check(r.Context, r.SQL); err != nil {
			return err
		}
	}
	for _, v := range j.Views {
		if err := g.verifyView(ctx, t, live[v.StableID], v); err != nil {
			return err
		}
	}
	for _, spec := range j.Tables {
		if p, ok := live[spec.StableID]; !ok || p.Kind != Table || p.Name != spec.Name || g.Objects[spec.StableID].SQLSHA256 != artifact.SHA256([]byte(spec.DDL)) {
			return ErrNotCompiled
		}
	}
	return nil
}

// SameReadback compares the exact catalog evidence. Dependency order is an
// implementation detail of the server, unlike argument position.
func SameReadback(a, b Readback) bool {
	left, err := ReadbackHash(a)
	right, other := ReadbackHash(b)
	return err == nil && other == nil && left == right
}

func ReadbackHash(r Readback) (string, error) {
	r.Dependencies = slices.Clone(r.Dependencies)
	slices.SortFunc(r.Dependencies, func(a, b Dependency) int {
		if a.Namespace != b.Namespace {
			return strings.Compare(a.Namespace, b.Namespace)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return artifact.Hash(r)
}
