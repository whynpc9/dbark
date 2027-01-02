package cli

import (
	"testing"

	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
)

func TestPrerequisiteSandboxCalls(t *testing.T) {
	routines := []progctx.Routine{
		{StableID: "1", Target: progctx.Target{Name: "a"}},
		{StableID: "2", Target: progctx.Target{Name: "b"}},
	}
	needs := []string{"2", "1"}
	deps := []sandbox.Dependency{{Name: "b"}, {Name: "a"}}
	if !exactCalls(nil, nil, nil) || !exactCalls(routines, needs, deps) {
		t.Fatal("exact catalog bindings refused")
	}
	if exactCalls(routines, needs, deps[:1]) || exactCalls(routines, needs, []sandbox.Dependency{{Name: "b"}, {Name: "b"}}) ||
		exactCalls(routines, []string{"1", "3"}, deps) || exactCalls(routines, needs, []sandbox.Dependency{{Name: "b"}, {Name: "A"}}) ||
		exactCalls(routines[:1], needs[:1], deps) {
		t.Fatal("accepted omitted, duplicate or substituted dependency")
	}
}
