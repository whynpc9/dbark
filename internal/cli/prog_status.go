package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/queue"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

const (
	// StatusVersion covers the JSON of prog status and prog next.
	StatusVersion = 3

	defaultItems = 100
	maxItems     = 10000
	maxListed    = 10 // needed objects and blockers of one item
)

type statusItem struct {
	PendingStrategies []string          `json:"pending_testing_strategies,omitempty"`
	Mode              string            `json:"verification_mode,omitempty"`
	Warning           string            `json:"warning,omitempty"`
	CatalogVersion    int               `json:"catalog_version,omitempty"`
	StableID          string            `json:"stable_id"`
	Name              string            `json:"qualified_name"`
	Kind              string            `json:"kind"`
	Verdict           triage.Verdict    `json:"verdict"`
	Order             int               `json:"order"`
	State             workspace.State   `json:"state"`
	Reason            string            `json:"reason"`
	Queue             queue.Place       `json:"queue"`
	Gate              string            `json:"next_gate,omitempty"`
	Waiting           []string          `json:"waiting_for,omitempty"` // stable ids
	Blockers          []progctx.Blocker `json:"blockers,omitempty"`
	ClaimID           string            `json:"claim_id,omitempty"`
	Final             string            `json:"final_status"`
	Differences       []string          `json:"approved_differences"`
	Pending           []string          `json:"pending"`
}

func (c *progCall) item(v *survey, id string) statusItem {
	e := v.Entry(id)
	i := statusItem{StableID: id, Name: e.QualifiedName, Kind: e.Kind, Verdict: e.Verdict, Order: e.Order, State: e.State, Reason: e.Reason, Queue: v.Place(id)}
	final := programOutcome(e)
	i.Final, i.Differences, i.Pending = final.Final, final.Differences, final.Pending
	i.Mode, i.Warning, i.CatalogVersion = final.Mode, final.Warning, final.CatalogVersion
	if e.Holder != nil {
		i.ClaimID = e.Holder.ClaimID
	}
	if i.Queue != queue.Done && i.Queue != queue.Excluded && i.Queue != queue.Blocked && i.Queue != queue.Invalid {
		if g, ok := e.State.NextGate(); ok {
			i.Gate = g.Name
		}
		i.Waiting = v.Unmet(id)
		i.Waiting = i.Waiting[:min(len(i.Waiting), maxListed)]
	}
	if e.State == workspace.Compiled && e.Conditions.Mode == disposition.CompiledOnly {
		i.Gate = "approve"
	}
	i.PendingStrategies = e.PendingStrategies
	i.Blockers = e.Blockers[:min(len(e.Blockers), maxListed)]
	return i
}

func (i statusItem) text() string {
	out := fmt.Sprintf("%-10s %-10s %s %s", i.Queue, i.State, i.StableID[:16], i.Name)
	out += "  " + i.Final
	if i.Warning != "" {
		out += "  " + i.Warning
	}
	if len(i.Differences) != 0 {
		out += "  approved differences " + strings.Join(i.Differences, ",")
	}
	if i.Reason != "" {
		out += "  " + i.Reason
	}
	for _, id := range i.Waiting {
		out += " needs:" + id[:16]
	}
	for _, b := range i.Blockers {
		out += " " + b.Reason
	}
	return out
}

func (v *survey) counts() map[queue.Place]int {
	out := map[queue.Place]int{}
	for _, p := range queue.Places {
		out[p] = 0
	}
	for _, id := range v.All() {
		out[v.Place(id)]++
	}
	return out
}

func countText(counts map[queue.Place]int) string {
	var out []string
	for _, p := range queue.Places {
		if counts[p] > 0 {
			out = append(out, fmt.Sprintf("%d %s", counts[p], p))
		}
	}
	return strings.Join(out, ", ")
}

type heldClaim struct {
	StableID string `json:"stable_id"`
	Name     string `json:"qualified_name"`
	workspace.Holder
	State   workspace.State `json:"state"`
	Release string          `json:"release_command"`
}

// advice is the one thing to do next, for somebody without any history.
type advice struct {
	// Action is triage, next, operator, wait or done.
	Action  string `json:"action"`
	Command string `json:"command,omitempty"`
}

// A separate list of pre-deployment decisions. It makes no assertion
// about deployment, and does not promote a compiled object to tested.
type untestedConsent struct {
	StableID string `json:"stable_id"`
	Name     string `json:"qualified_name"`
	Warning  string `json:"warning"`
	Approval string `json:"approval_hash"`
}

type statusResult struct {
	Untested      []untestedConsent       `json:"compiled_only_consents,omitempty"`
	FormatVersion int                     `json:"format_version"`
	Status        string                  `json:"status"`
	RunID         string                  `json:"run_id"`
	Complete      bool                    `json:"inventory_complete"`
	Triaged       bool                    `json:"triaged"`
	PlanHash      string                  `json:"plan_hash"`
	Sandbox       bool                    `json:"sandbox_registered"`
	Objects       int                     `json:"object_count"`
	States        map[workspace.State]int `json:"states"`
	Queue         map[queue.Place]int     `json:"queue"`
	ClaimCount    int                     `json:"claim_count"`
	Claims        []heldClaim             `json:"claims"`
	Items         []statusItem            `json:"items"`
	Omitted       int                     `json:"items_omitted"`
	Next          advice                  `json:"next"`
}

// progStatus is a complete start for a new session. It writes nothing except
// its lock files, and its size is bounded by --limit.
func progStatus(c *progCall) int {
	limit := c.flags.Int("limit", defaultItems, "largest number of listed objects")
	if !c.parse(0, -1) || *limit < 0 || *limit > maxItems || c.claim != "" {
		return c.misuse()
	}
	root, err := c.openRoot(locks.Shared)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	r := statusResult{FormatVersion: StatusVersion, Status: "prog_status", RunID: root.RunID, Complete: root.Inventory.Complete, PlanHash: root.PlanHash,
		Objects: len(root.Inventory.Objects), States: map[workspace.State]int{}, Queue: map[queue.Place]int{}, Claims: []heldClaim{}, Items: []statusItem{}}
	v, err := c.survey(root)
	if errors.Is(err, workspace.ErrNotTriaged) {
		r.Next = advice{"triage", c.command("triage")}
		return c.emit(r, "not triaged\nnext: "+r.Next.Command, OK)
	}
	if err != nil {
		return c.fail(err, Unsafe)
	}
	r.Triaged, r.Sandbox, r.Queue = true, v.registry != nil, v.counts()
	for _, id := range v.All() {
		e := v.Entry(id)
		r.States[e.State]++
		if e.Holder != nil {
			if r.ClaimCount++; len(r.Claims) < max(*limit, 1) {
				r.Claims = append(r.Claims, heldClaim{id, e.QualifiedName, *e.Holder, e.State, c.command("release", id, "--force", e.Holder.ClaimID)})
			}
		}
	}
	listed := []string{}
	for _, name := range c.objects {
		o, err := root.Find(name)
		if err != nil {
			return c.fail(err, Unsafe)
		}
		listed = append(listed, o.StableID)
	}
	if len(c.objects) == 0 {
		for _, p := range queue.Places {
			listed = append(listed, v.In(p)...)
		}
	}
	for _, id := range listed[:min(len(listed), *limit)] {
		item := c.item(v, id)
		r.Items = append(r.Items, item)
		g := v.Entry(id).Conditions
		if item.State == workspace.Compiled && g.Mode == disposition.CompiledOnly && g.Valid() {
			r.Untested = append(r.Untested, untestedConsent{id, item.Name, g.Warning, g.Decisions[0]})
		}
	}
	r.Omitted = len(listed) - len(r.Items)
	code := OK
	switch {
	case r.Queue[queue.Invalid] > 0:
		r.Next, code = advice{Action: "operator"}, Unsafe
	case r.Queue[queue.Ready] > 0:
		r.Next = advice{"next", c.command("next")}
	case r.Queue[queue.Claimed] > 0:
		r.Next = advice{Action: "wait"}
	case r.Queue[queue.NeedsInit] > 0:
		r.Next = advice{"operator", c.command("workspace init", "--config FILE")}
	case r.Objects > r.Queue[queue.Done]+r.Queue[queue.Excluded]:
		r.Next = advice{Action: "operator"}
	default:
		r.Next = advice{Action: "done"}
	}
	text := fmt.Sprintf("%d objects: %s\n", r.Objects, countText(r.Queue))
	for _, h := range r.Claims {
		text += fmt.Sprintf("claim %s by %q on %q since %s: %s\n", h.ClaimID, h.Holder.Name, h.Host, h.ClaimedAt.Format("2006-01-02 15:04:05Z"), h.Name)
	}
	for _, i := range r.Items {
		text += i.text() + "\n"
	}
	for _, item := range r.Untested {
		text += fmt.Sprintf("compiled_only consent  %s  %s\n", item.Warning, item.Name)
	}
	if r.Omitted > 0 {
		text += fmt.Sprintf("%d more objects, see --limit\n", r.Omitted)
	}
	text += "next: " + r.Next.Action
	if r.Next.Command != "" {
		text += ", " + r.Next.Command
	}
	return c.emit(r, text, code)
}
