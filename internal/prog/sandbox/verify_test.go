package sandbox

import (
	"errors"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
)

// A test must not run against anything but what compile proved.
func TestVerify(t *testing.T) {
	breached := errors.New("breached")
	for name, c := range map[string]struct {
		change func(*server, *Registry, *Job)
		want   error
	}{
		"unchanged":       {func(*server, *Registry, *Job) {}, nil},
		"isolation":       {func(s *server, _ *Registry, _ *Job) { s.check = breached }, breached},
		"foreign object":  {func(s *server, _ *Registry, _ *Job) { s.add(Table, "x") }, ErrForeign},
		"replaced object": {func(s *server, _ *Registry, _ *Job) { s.objects[len(s.objects)-1].ID += 50 }, ErrForeign},
		"dropped objects": {func(s *server, _ *Registry, _ *Job) { s.objects = nil }, ErrNotCompiled},
		"invalid object":  {func(s *server, _ *Registry, _ *Job) { s.objects[len(s.objects)-1].Valid = false }, ErrNotCompiled},
		"other text":      {func(_ *server, _ *Registry, j *Job) { j.SQL = []byte("changed") }, ErrNotCompiled},
		"stored text":     {func(s *server, _ *Registry, _ *Job) { s.readback = func(r *Readback) { r.SourceStored = false } }, ErrNotCompiled},
		"other signature": {func(s *server, _ *Registry, _ *Job) { s.readback = func(r *Readback) { r.Returns.Type = "BIGINT" } }, ErrNotCompiled},
		"other table":     {func(_ *server, _ *Registry, j *Job) { j.Tables[0].DDL += " changed" }, ErrNotCompiled},
		"missing routine": {func(_ *server, _ *Registry, j *Job) { j.Routines = []RoutineSpec{{StableID: "g"}} }, ErrNotCompiled},
		"other profile":   {func(_ *server, _ *Registry, j *Job) { j.Context.ProfileID = "q" }, artifact.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			_, g := start(t)
			s, j := &server{}, job()
			if r, err := g.Compile(t.Context(), s, j); err != nil || !r.Passed() {
				t.Fatal(err, codes(r))
			}
			c.change(s, g, &j)
			if err := g.Verify(t.Context(), s, j); !errors.Is(err, c.want) {
				t.Fatalf("want %v, got %v", c.want, err)
			}
		})
	}
}
