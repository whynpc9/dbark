package cli

import (
	"encoding/json"
	"fmt"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/secretscan"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// contextBuilder derives the owned files of a workspace from the bound plan
// and profile. Init and every later command use the same code, so a stored
// file never has to be trusted.
type contextBuilder struct {
	root    *workspace.Root
	plan    plan.Plan
	profile profile.Report
	dialect lint.Dialect
}

func newContextBuilder(root *workspace.Root) (*contextBuilder, error) {
	b := &contextBuilder{root: root}
	var err error
	if b.plan, err = root.Plan(); err != nil {
		return nil, err
	}
	if b.profile, err = root.Profile(); err != nil {
		return nil, err
	}
	var ok bool
	if b.plan.FormatVersion == plan.PrereqVersion && b.plan.Prerequisites == nil {
		b.dialect = lint.DM8PrerequisiteDialect()
	} else if b.dialect, ok = lint.For(b.plan.Target.Kind); !ok {
		return nil, inventory.ErrUnsupportedSource
	}
	return b, nil
}

func (b *contextBuilder) draft(o inventory.Object, text string, ap *samples.Approval) (workspace.Draft, progctx.Context, error) {
	d := workspace.Draft{Source: []byte(text)}
	if artifact.SHA256(d.Source) != o.Definition.SHA256 {
		return d, progctx.Context{}, artifact.ErrInvalid
	}
	out, err := o.Outline(b.root.Inventory.Source, text)
	if err != nil {
		return d, progctx.Context{}, err
	}
	if d.Outline, err = json.MarshalIndent(out, "", "  "); err != nil {
		return d, progctx.Context{}, err
	}
	d.Outline = append(d.Outline, '\n')
	item, err := b.root.Verdict(o.StableID)
	if err != nil {
		return d, progctx.Context{}, err
	}
	c, err := progctx.Build(progctx.Input{Object: o, Verdict: item, Inventory: b.root.Inventory, Plan: b.plan, Profile: b.profile,
		SourceText: text, SampleApproval: ap,
		LintRules: b.dialect.Rules, Functions: b.dialect.Allowed(b.profile.Functions), Header: b.dialect.Header})
	if err != nil {
		return d, c, err
	}
	d.SecretScan = c.SecretScan
	d.Context, err = c.Encode()
	return d, c, err
}

type initResult struct {
	stateResult
	Verdict     triage.Verdict    `json:"verdict"`
	Created     bool              `json:"created"`
	Sensitive   bool              `json:"sensitive"`
	FixtureMode string            `json:"fixture_mode"`
	SecretScan  secretscan.Report `json:"secret_scan"`
	Blockers    []progctx.Blocker `json:"blockers"`
}

// progWorkspaceInit is an operator command: it reads the definitions from
// the source again and refuses any that changed since inspect.
func progWorkspaceInit(c *progCall) int {
	path := c.flags.String("config", "", "migration YAML")
	planFile := c.flags.String("plan", "", "approved plan.json")
	expected := c.flags.String("expected-plan-hash", "", "approved plan hash")
	if !c.parse(0, -1) || *path == "" || (*planFile == "") != (*expected == "") {
		return c.misuse()
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	// Everybody else has to wait: the plan may change under them. The
	// operator refreshes owned files only, so claims do not matter here.
	c.passive = true
	root, err := c.openRoot(locks.Exclusive)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	if root.Triage == nil {
		return c.fail(workspace.ErrNotTriaged, Blocked)
	}
	var chosen []inventory.Object
	for _, name := range c.objects {
		o, err := root.Find(name)
		if err != nil {
			return c.fail(err, Unsafe)
		}
		item, err := root.Verdict(o.StableID)
		if err != nil {
			return c.fail(err, Unsafe)
		}
		if item.Verdict == triage.Blocked || item.Verdict == triage.Excluded || o.Definition.State != inventory.Readable {
			return c.fail(&workspace.VerdictError{Item: item}, Blocked)
		}
		chosen = append(chosen, o)
	}
	if len(c.objects) == 0 {
		for _, item := range root.Triage.Items {
			if item.Verdict == triage.Eligible {
				o, _ := root.Inventory.Find(item.StableID)
				chosen = append(chosen, o)
			}
		}
	}
	if *planFile != "" {
		if err := root.Bind(*planFile, *expected, cfg.Target.ProfileFile); err != nil {
			return c.fail(err, Unsafe)
		}
	}
	builder, err := newContextBuilder(root)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	live, code := c.readSource(cfg)
	if code != OK {
		return code
	}
	results, text := []initResult{}, ""
	for _, o := range chosen {
		now, ok := live.Find(o.StableID)
		before, err := o.Digest()
		if err != nil {
			return c.fail(err, Unsafe)
		}
		if after, err := now.Digest(); !ok || err != nil || after != before {
			fmt.Fprintf(c.stderr, "%s changed in the source after prog inspect. Inspect and triage again\n", o.QualifiedName)
			return Unsafe
		}
		definition, _ := live.Text(o.StableID)
		var existingApproval *samples.Approval
		if root.Exists(o.StableID) {
			if prev, err := root.Workspace(o); err == nil {
				if prev.ObjectDigest == before {
					existingApproval = prev.ActiveSampleApproval()
				}
				prev.Close()
			}
		}
		draft, built, err := builder.draft(o, definition, existingApproval)
		if err != nil {
			fmt.Fprintln(c.stderr, o.QualifiedName)
			return c.fail(err, Unsafe)
		}
		if built.SecretScan.ReviewRequired {
			fmt.Fprintf(c.stderr, "warning: suspected secrets flagged in %s (%d finding(s)); heuristic scan only, review before sharing with an agent\n",
				o.QualifiedName, len(built.SecretScan.Findings))
		}
		created, err := root.Init(o, draft)
		if err != nil {
			return c.fail(err, Unsafe)
		}
		s, err := c.openIn(builder, o.StableID)
		if err != nil {
			return c.fail(err, Unsafe)
		}
		r := initResult{
			stateResult: s.state("initialized"),
			Verdict:     s.space.Verdict.Verdict,
			Created:     created,
			Sensitive:   s.space.Privacy.Sensitive,
			FixtureMode: s.space.Privacy.FixtureMode,
			SecretScan:  built.SecretScan,
			Blockers:    built.Blockers,
		}
		s.Close()
		results = append(results, r)
		text += fmt.Sprintf("%s %s %s\n", r.State, r.StableID[:16], r.Name)
		if r.SecretScan.ReviewRequired {
			text += fmt.Sprintf("  secret_scan: %d suspected finding(s) (heuristic only; review required)\n", len(r.SecretScan.Findings))
		}
		for _, b := range r.Blockers {
			text += fmt.Sprintf("  blocked: %s %s\n", b.Reason, b.Name)
			code = Blocked
		}
	}
	if text == "" {
		text = "no agent_eligible objects"
	}
	return c.emit(struct {
		Status    string       `json:"status"`
		PlanHash  string       `json:"plan_hash"`
		ProfileID string       `json:"profile_id"`
		Items     []initResult `json:"workspaces"`
	}{"workspaces_ready", root.PlanHash, root.ProfileID, results}, text, code)
}

// progContext prints context.json after bringing it up to date.
func progContext(c *progCall) int {
	if !c.parse(1, 1) {
		return c.misuse()
	}
	c.passive = true // reading the context is no work on the object
	s, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer s.Close()
	text, err := s.context.Encode()
	if err != nil {
		return c.fail(err, Unsafe)
	}
	code := OK
	if len(s.context.Blockers) > 0 {
		code = Blocked
	}
	return c.emit(s.context, string(text), code)
}
