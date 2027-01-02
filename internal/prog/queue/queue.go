// Package queue decides who can work on what. It knows the gates only
// through workspace.Stages, so a new gate needs no change here.
package queue

import (
	"cmp"
	"slices"

	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// Place says what an object is waiting for.
type Place string

const (
	Ready     Place = "ready"      // the next free agent gets it
	Claimed   Place = "claimed"    // an agent holds it
	Waiting   Place = "waiting"    // a needed object is not compiled
	NeedsInit Place = "needs_init" // the operator has to run workspace init
	Human     Place = "human"      // manual work or a pending untested release
	Blocked   Place = "blocked"    // by triage, or nothing can compile it
	Excluded  Place = "excluded"
	Done      Place = "done"    // every gate that an agent can pass
	Invalid   Place = "invalid" // files owned by dbark were changed
)

// Places is the order of a status listing: what needs attention comes first.
var Places = []Place{Invalid, Claimed, Ready, Waiting, NeedsInit, Human, Blocked, Done, Excluded}

// Entry is one object as its files and the triage show it right now. State
// must be freshly derived. A stored one can be outdated.
type Entry struct {
	triage.Item
	Workspace bool // it exists
	Invalid   bool
	State     workspace.State
	Reason    string
	Blockers  []progctx.Blocker
	Holder    *workspace.Holder
	// Optional decision and deployment references for the cutover listing.
	ReviewHash, DeploymentRun, DeploymentPlan string
	Conditions                                disposition.Conditions
	PendingStrategies                         []string
}

type Queue struct {
	entries map[string]Entry
	order   []string // by wave and name
}

func New(entries []Entry) *Queue {
	q := &Queue{entries: make(map[string]Entry, len(entries))}
	slices.SortFunc(entries, func(a, b Entry) int {
		// Members of a cycle have order -1 and come last.
		return cmp.Or(cmp.Compare(uint(a.Order), uint(b.Order)), cmp.Compare(a.QualifiedName, b.QualifiedName), cmp.Compare(a.StableID, b.StableID))
	})
	for _, e := range entries {
		q.entries[e.StableID] = e
		q.order = append(q.order, e.StableID)
	}
	return q
}

// Update replaces what is known about one object.
func (q *Queue) Update(e Entry) { q.entries[e.StableID] = e }

func (q *Queue) Entry(id string) Entry { return q.entries[id] }

// Unmet lists the needed objects that are not compiled. An excluded one is
// never met: triage blocks its callers, because they call something that the
// target will not have.
func (q *Queue) Unmet(id string) []string {
	var out []string
	for _, need := range q.entries[id].Needs {
		if e, ok := q.entries[need]; !ok || e.Invalid || !e.State.Reached(workspace.Compiled) {
			out = append(out, need)
		}
	}
	return out
}

func (q *Queue) Place(id string) Place {
	e := q.entries[id]
	_, open := e.State.NextGate()
	switch {
	case e.Invalid:
		return Invalid
	case e.Verdict == triage.Excluded:
		return Excluded
	case e.Verdict == triage.Blocked || len(e.Blockers) > 0:
		return Blocked
	case e.State == workspace.Tested && len(e.PendingStrategies) != 0:
		return Human
	case !open:
		return Done
	case e.Holder != nil:
		return Claimed
	case e.Verdict != triage.Eligible || e.State == workspace.Compiled && e.Conditions.Mode == disposition.CompiledOnly:
		return Human
	case !e.Workspace || workspace.NeedsInitReason(e.Reason):
		return NeedsInit
	case len(q.Unmet(id)) > 0:
		return Waiting
	}
	return Ready
}

// Claimable reports whether an agent may take an object that somebody asked
// for by name. That includes manual_only objects and finished ones.
func (q *Queue) Claimable(id string) bool {
	e := q.entries[id]
	switch q.Place(id) {
	case Ready:
		return true
	case Human, Done:
		return e.Workspace && e.Holder == nil && !workspace.NeedsInitReason(e.Reason) && len(q.Unmet(id)) == 0
	}
	return false
}

// In lists the objects at the given places, in working order.
func (q *Queue) In(places ...Place) []string {
	var out []string
	for _, id := range q.order {
		if slices.Contains(places, q.Place(id)) {
			out = append(out, id)
		}
	}
	return out
}

// All is the working order of every object.
func (q *Queue) All() []string { return q.order }

// Step names the command that continues an object: read the context first,
// go back to the first gate after a failure, or run the next gate.
func Step(s workspace.State, reason string) string {
	g, ok := s.NextGate()
	switch {
	case !ok:
		return ""
	case s == workspace.Pending:
		return "context"
	case reason == g.Name+"_failed":
		return workspace.Stages[0].Name
	}
	return g.Name
}
