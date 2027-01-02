package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/queue"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/twin"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// peek derives the state of an object like open does, but takes no lock and
// writes nothing. Closing it does not close the prog directory.
func (b *contextBuilder) peek(registry *sandbox.Registry, reg *twin.Registration, id string) (*subject, error) {
	s := &subject{root: b.root, builder: b, dialect: b.dialect, registry: registry, twin: reg, peek: true}
	o, ok := b.root.Inventory.Find(id)
	if !ok {
		return nil, artifact.ErrInvalid
	}
	var err error
	if s.space, err = b.root.Workspace(o); err == nil {
		err = s.refresh()
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// survey is one look at the whole run.
type survey struct {
	root     *workspace.Root
	builder  *contextBuilder // nil until a plan is bound
	registry *sandbox.Registry
	twin     *twin.Registration
	*queue.Queue
}

func (v *survey) loadRegistry() (err error) {
	if v.registry, err = sandbox.Load(v.root); err != nil && !errors.Is(err, sandbox.ErrNotAdmitted) {
		return err
	}
	v.twin, err = loadTwin(v.root)
	return err
}

// survey derives the state of every object from its files. The stored states
// are not used, because an input may have changed since a command last ran.
func (c *progCall) survey(root *workspace.Root) (*survey, error) {
	v := &survey{root: root}
	if root.Triage == nil {
		return nil, workspace.ErrNotTriaged
	}
	var err error
	if v.builder, err = newContextBuilder(root); err != nil && !errors.Is(err, workspace.ErrNotBound) {
		return nil, err
	}
	if err := v.loadRegistry(); err != nil {
		return nil, err
	}
	items := root.Triage.Items
	entries, errs := make([]queue.Entry, len(items)), make([]error, len(items))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), 16) {
		wg.Go(func() {
			for c.ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(items) {
					return
				}
				entries[i], errs[i] = v.look(items[i])
			}
		})
	}
	wg.Wait()
	if err := errors.Join(append(errs, c.ctx.Err())...); err != nil {
		return nil, err
	}
	v.Queue = queue.New(entries)
	return v, nil
}

// look reports damage and limits of one object as part of its entry, so that
// they never hide the rest of the queue.
func (v *survey) look(item triage.Item) (queue.Entry, error) {
	e := queue.Entry{Item: item, State: workspace.Pending, Reason: "no_workspace", Workspace: v.root.Exists(item.StableID)}
	switch item.Verdict {
	case triage.Blocked:
		e.State, e.Reason = workspace.Blocked, strings.Join(item.Reasons, ",")
	case triage.Excluded:
		e.State, e.Reason = workspace.Excluded, strings.Join(item.Reasons, ",")
	}
	if !e.Workspace {
		if v.builder != nil {
			e.Blockers = kindBlocker(v.builder.dialect, item.Kind)
		}
		return e, nil
	}
	if v.builder == nil {
		return e, artifact.ErrInvalid // init binds the plan first
	}
	s, err := v.builder.peek(v.registry, v.twin, item.StableID)
	switch {
	case errors.Is(err, progctx.ErrTooLarge):
		e.Blockers, e.Holder = []progctx.Blocker{{Reason: "context_too_large"}}, v.root.Holder(item.StableID)
		return e, nil
	case errors.Is(err, artifact.ErrInvalid), errors.Is(err, workspace.ErrTooLarge):
		e.Invalid, e.State, e.Reason, e.Holder = true, workspace.Pending, "invalid_files", v.root.Holder(item.StableID)
		return e, nil
	case err != nil:
		return e, err
	}
	defer s.Close()
	e.State, e.Reason, e.Holder = s.space.State, s.space.Reason, s.space.Holder()
	// Do not hand an explicit untested opt-in back to the automatic
	// queue while it is awaiting a separate human release decision.
	if e.State == workspace.Compiled && e.Reason == "test_not_run" && s.inputs[workspace.InConsents] != "" {
		if grant, err := s.releaseConditions(true); err == nil {
			e.Conditions = grant
		}
	}
	if e.State == workspace.Tested && e.Verdict == triage.ManualOnly {
		if q, err := s.decisions(); err == nil {
			e.PendingStrategies = q.Decisions.Pending(q.Basis, q.Proposal, q.ManualRisks)
		} else {
			e.Invalid, e.Reason = true, "invalid_disposition"
		}
	}
	if e.State.Reached(workspace.Approved) && s.decision(&e) != nil {
		e.Invalid, e.State, e.Reason = true, workspace.Drafting, "invalid_approval_or_receipt"
		return e, nil
	}
	if !workspace.NeedsInitReason(e.Reason) {
		e.Blockers = append(s.context.Blockers, kindBlocker(s.dialect, item.Kind)...)
	}
	return e, nil
}

func (v *survey) again(id string) error {
	e, err := v.look(v.Entry(id).Item)
	if err == nil {
		v.Update(e)
	}
	return err
}

// command writes out what to run next.
func (c *progCall) command(args ...string) string {
	if c.dir != "prog" {
		args = append(args, "--dir", shellWord(c.dir, filepath.Separator))
	}
	return "dbark prog " + strings.Join(args, " ")
}

// shellWord quotes a path for a POSIX shell, where nothing is special between
// single quotes. An agent may paste the command, so a directory name must
// never be expanded or executed.
func shellWord(s string, separator rune) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-./:", r) || r == separator)
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// step is the command that continues an object, with its required flags.
func (c *progCall) step(s workspace.State, reason, id, token string) string {
	name := queue.Step(s, reason)
	usage, _, _ := strings.Cut(c.usageOf(name), " [")
	args := []string{name, strings.Replace(usage, "OBJECT", id, 1)}
	if name != "context" {
		args = append(args, "--claim", token)
	}
	return c.command(args...)
}

type nextResult struct {
	stateResult
	Kind     string         `json:"kind"`
	Verdict  triage.Verdict `json:"verdict"`
	Claim    string         `json:"claim"` // the token. It is printed once and stored nowhere
	ClaimID  string         `json:"claim_id"`
	Gate     string         `json:"next_gate,omitempty"`
	Dir      string         `json:"workspace"`
	Continue string         `json:"next_command,omitempty"`
	Release  string         `json:"release_command"`
}

// progNext hands one object to the calling agent. Survey optimistically
// outside the queue lock so agents can scan large runs in parallel.
func progNext(c *progCall) int {
	name := c.flags.String("as", "agent", "name that other people see")
	if !c.parse(0, 1) || !plainText(*name) || len(*name) > 64 || c.claim != "" {
		return c.misuse()
	}
	root, err := c.openRoot(locks.Shared)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	var asked inventory.Object
	if len(c.objects) > 0 {
		if asked, err = root.Find(c.objects[0]); err != nil {
			return c.fail(err, Unsafe)
		}
	}
	v, err := c.survey(root)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if asked.StableID != "" {
		id := asked.StableID
		if err := c.lock(id, locks.Exclusive); err != nil {
			return c.fail(err, Unsafe)
		}
		if err := v.confirm(id); err != nil {
			return c.fail(err, Unsafe)
		}
		if e := v.Entry(id); e.Holder != nil {
			return c.fail(&workspace.ClaimedError{Holder: *e.Holder}, Blocked)
		}
		if !v.Claimable(id) {
			i := c.item(v, id)
			code := Blocked
			if i.Queue == queue.Invalid {
				code = Unsafe
			}
			return c.emit(struct {
				Status string `json:"status"`
				statusItem
			}{"not_available", i}, i.text(), code)
		}
		return c.take(v, id, *name)
	}
	if err := c.lock(locks.Queue, locks.Exclusive); err != nil {
		return c.fail(err, Unsafe)
	}
	if id, _, err := c.lockReady(v); err != nil {
		return c.fail(err, Unsafe)
	} else if id != "" {
		return c.take(v, id, *name)
	}
	// A release or recompile may have made even a finished object ready.
	// A queue lock alone cannot keep the registry stable for the last scan.
	// Never wait here: a sandbox writer can itself be waiting for the root.
	if err := c.locks.Acquire(c.ctx, locks.Sandbox, locks.Shared, 0, nil); err != nil {
		var busy *locks.BusyError
		if errors.As(err, &busy) {
			return c.queueResult(v, true)
		}
		return c.fail(err, Unsafe)
	}
	v, err = c.survey(root)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	id, busy, err := c.lockReady(v)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if id != "" {
		return c.take(v, id, *name)
	}
	return c.queueResult(v, busy)
}

// Nothing to hand out. The exit code says whether waiting can help.
func (c *progCall) queueResult(v *survey, busy bool) int {
	counts := v.counts()
	status, code := "queue_done", OK
	switch {
	case busy || counts[queue.Claimed] > 0:
		status, code = "queue_waiting", Recoverable
	case counts[queue.Invalid] > 0:
		status, code = "queue_blocked", Unsafe
	case len(v.All()) > counts[queue.Done]+counts[queue.Excluded]:
		status, code = "queue_blocked", Blocked
	}
	return c.emit(struct {
		Status string              `json:"status"`
		Queue  map[queue.Place]int `json:"queue"`
	}{status, counts}, status+": "+countText(counts), code)
}

// lockReady leaves the first confirmed candidate locked for take. If none
// is available, busy says whether another writer held a workspace lock.
func (c *progCall) lockReady(v *survey) (string, bool, error) {
	busy := false
	// Confirming a candidate may make a later caller ready in this pass.
	for _, id := range v.All() {
		if v.Place(id) != queue.Ready {
			continue
		}
		if err := c.locks.Acquire(c.ctx, id, locks.Exclusive, 0, nil); err != nil {
			var b *locks.BusyError
			if !errors.As(err, &b) {
				return "", false, err
			}
			busy = true
			continue
		}
		if err := v.confirm(id); err != nil {
			return "", false, err
		}
		if v.Place(id) == queue.Ready {
			return id, false, nil
		}
		c.locks.Release(id)
	}
	return "", busy, nil
}

// A compile may have finished since the survey. Under the workspace lock,
// use a fresh registry for the candidate, its dependencies and the claim.
func (v *survey) confirm(id string) error {
	if err := v.loadRegistry(); err != nil {
		return err
	}
	for _, id := range append([]string{id}, v.Entry(id).Needs...) {
		if err := v.again(id); err != nil {
			return err
		}
	}
	return nil
}

// take needs the lock of the workspace.
func (c *progCall) take(v *survey, id, name string) int {
	s, err := v.builder.peek(v.registry, v.twin, id)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer s.Close()
	host, _ := os.Hostname() // informative only
	h, token := workspace.NewHolder(name, host)
	if err := s.space.Claim(h); err != nil {
		return c.fail(err, Unsafe)
	}
	r := nextResult{stateResult: s.state("claimed"), Kind: s.space.Kind, Verdict: s.space.Verdict.Verdict, Claim: token, ClaimID: h.ClaimID,
		Dir: filepath.Join(c.dir, id), Release: c.command("release", id, "--claim", token)}
	if g, ok := s.space.State.NextGate(); ok {
		r.Gate = g.Name
		r.Continue = c.step(s.space.State, s.space.Reason, id, token)
	}
	text := fmt.Sprintf("%s %s\nworkspace: %s\nclaim: %s\n", r.State, r.Name, r.Dir, token)
	if r.Continue != "" {
		text += "next: " + r.Continue + "\n"
	}
	return c.emit(r, text+"when done: "+r.Release, OK)
}

// progRelease gives an object back. An agent uses its token. After a crash
// anybody can use the public id of the claim that they mean to end.
func progRelease(c *progCall) int {
	force := c.flags.String("force", "", "claim_id from prog status")
	if !c.parse(1, 1) || (c.claim == "") == (*force == "") {
		return c.misuse()
	}
	root, err := c.openRoot(locks.Shared)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	o, err := root.Find(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	// A command that still runs on the object finishes first.
	if err := c.lock(o.StableID, locks.Exclusive); err != nil {
		return c.fail(err, Unsafe)
	}
	claim := *force
	if c.claim != "" {
		claim = workspace.ClaimID(c.claim)
	}
	h, err := root.Release(o.StableID, claim)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	return c.emit(struct {
		Status   string           `json:"status"`
		StableID string           `json:"stable_id"`
		Name     string           `json:"qualified_name"`
		Forced   bool             `json:"forced"`
		Holder   workspace.Holder `json:"holder"`
	}{"released", o.StableID, o.QualifiedName, *force != "", h}, "released "+o.QualifiedName, OK)
}
