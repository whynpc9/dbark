package queue

import (
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func entry(id string, order int, s workspace.State, needs ...string) Entry {
	return Entry{Item: triage.Item{StableID: id, QualifiedName: id, Verdict: triage.Eligible, Order: order, Needs: needs}, Workspace: true, State: s}
}

func TestPlaces(t *testing.T) {
	with := func(e Entry, f func(*Entry)) Entry { f(&e); return e }
	held := &workspace.Holder{ClaimID: "1"}
	q := New([]Entry{
		with(entry("cycle", -1, workspace.Pending), func(e *Entry) { e.Verdict = triage.ManualOnly }),
		entry("caller_lint", 1, workspace.Pending, "done", "lint"),
		entry("caller_done", 1, workspace.LintOK, "done"),
		entry("caller_gone", 1, workspace.Pending, "nowhere"),
		entry("caller_invalid", 1, workspace.Pending, "invalid"),
		entry("caller_held_done", 1, workspace.Pending, "held_done"),
		entry("lint", 0, workspace.LintOK),
		entry("compiled", 0, workspace.Compiled),
		entry("caller_compiled", 1, workspace.Pending, "compiled"),
		entry("done", 0, workspace.Tested),
		with(entry("held_done", 0, workspace.Tested), func(e *Entry) { e.Holder = held }),
		with(entry("held", 0, workspace.Pending), func(e *Entry) { e.Holder = held }),
		with(entry("held_manual", 0, workspace.Pending), func(e *Entry) { e.Holder, e.Verdict = held, triage.ManualOnly }),
		with(entry("invalid", 0, workspace.Compiled), func(e *Entry) { e.Invalid = true }),
		with(entry("blocker", 0, workspace.Pending), func(e *Entry) { e.Blockers = []progctx.Blocker{{Reason: "x"}} }),
		with(entry("blocked", 0, workspace.Blocked), func(e *Entry) { e.Verdict = triage.Blocked }),
		with(entry("excluded", 0, workspace.Excluded), func(e *Entry) { e.Verdict = triage.Excluded }),
		with(entry("absent", 0, workspace.Pending), func(e *Entry) { e.Workspace = false }),
		with(entry("stale", 0, workspace.Pending), func(e *Entry) { e.Reason = workspace.SourceChanged }),
	})
	for id, want := range map[string]Place{"cycle": Human, "caller_lint": Waiting, "caller_done": Ready, "caller_gone": Waiting, "caller_invalid": Waiting, "caller_held_done": Ready,
		"lint": Ready, "compiled": Ready, "caller_compiled": Ready, "done": Done, "held_done": Done, "held": Claimed, "held_manual": Claimed, "invalid": Invalid, "blocker": Blocked, "blocked": Blocked, "excluded": Excluded,
		"absent": NeedsInit, "stale": NeedsInit} {
		if got := q.Place(id); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	if got := strings.Join(q.In(Ready), " "); got != "compiled lint caller_compiled caller_done caller_held_done" {
		t.Error("order", got)
	}
	if all := q.All(); all[len(all)-1] != "cycle" {
		t.Error("cycles belong last", all)
	}
	for id, want := range map[string]bool{"cycle": true, "done": true, "lint": true, "held": false, "held_done": false, "blocker": false, "caller_lint": false, "absent": false} {
		if q.Claimable(id) != want {
			t.Error("claimable", id, !want)
		}
	}
	q.Update(entry("lint", 0, workspace.Compiled))
	if q.Place("caller_lint") != Ready {
		t.Error("update ignored")
	}
}

// Later tickets append gates. The queue has to follow without a change, and
// must stop where only a person can continue.
func TestNewGatesAreFollowed(t *testing.T) {
	old := workspace.Stages
	defer func() { workspace.Stages = old }()
	workspace.Stages = []workspace.Stage{{Name: "lint", State: workspace.LintOK}, {Name: "compile", State: workspace.Compiled},
		{Name: "test", State: workspace.Tested}, {Name: "approve", State: workspace.Approved}}
	q := New([]Entry{entry("a", 0, workspace.Compiled), entry("b", 1, workspace.Tested, "a"), entry("c", 1, workspace.Pending, "b"), entry("d", 1, workspace.Approved)})
	if got := q.In(Ready); !slices.Equal(got, []string{"a", "c"}) {
		t.Fatal(got)
	}
	if got := q.In(Done); !slices.Equal(got, []string{"b", "d"}) {
		t.Fatal(got)
	}
	for _, c := range []struct {
		state        workspace.State
		reason, want string
	}{{workspace.Pending, "no_target", "context"}, {workspace.Drafting, "lint_not_run", "lint"}, {workspace.Drafting, "lint_failed", "lint"}, {workspace.LintOK, "compile_not_run", "compile"},
		{workspace.LintOK, "compile_failed", "lint"}, {workspace.LintOK, "object_changed", "compile"}, {workspace.Compiled, "test_failed", "lint"}, {workspace.Compiled, "test_not_run", "test"},
		{workspace.Tested, "approve_not_run", ""}} {
		if got := Step(c.state, c.reason); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.state, c.reason, got, c.want)
		}
	}
}

func TestUnresolvedOperatorDecisionsStayOffTheAutomaticQueue(t *testing.T) {
	untested := entry("untested", 0, workspace.Compiled)
	untested.Conditions.Mode = disposition.CompiledOnly
	pending := entry("pending", 0, workspace.Tested)
	pending.Verdict, pending.PendingStrategies = triage.ManualOnly, []string{"transaction_control"}
	q := New([]Entry{untested, pending})
	for _, id := range q.All() {
		if q.Place(id) != Human || !q.Claimable(id) {
			t.Fatal("explicit human attention required")
		}
	}
	pending.PendingStrategies = nil
	untested.Conditions = disposition.Conditions{}
	q.Update(untested)
	q.Update(pending)
	if q.Place("untested") != Ready || q.Place("pending") != Done {
		t.Fatal("stale decision affected scheduling")
	}
}
