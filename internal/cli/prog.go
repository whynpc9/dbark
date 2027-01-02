package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/readonly"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/twin"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// progCommands maps a subcommand to its handler. Each lives in its own file.
var progCommands = map[string]struct {
	usage string
	run   func(*progCall) int
}{
	"inspect":          {"--config FILE", progInspect},
	"triage":           {"", progTriage},
	"exclude":          {"OBJECT --reason TEXT [--move-to-app TEXT]", progExclude},
	"workspace init":   {"[OBJECT ...] --config FILE [--plan FILE --expected-plan-hash SHA256]", progWorkspaceInit},
	"workspace sample": {"OBJECT --config FILE --reason TEXT [--table NAME ...] [--limit N]", progWorkspaceSample},
	"context":          {"OBJECT", progContext},
	"lint":             {"OBJECT", progLint},
	"compile":          {"OBJECT --config FILE", progCompile},
	"approve":          {"OBJECT --approver NAME [--config FILE] [--production-readonly | --compiled-only] [--signing-key FILE --expected-review-hash SHA256 [--approve-item SHA256 ...]]", progApprove},
	"review":           {"OBJECT [--compiled-only]", progReview},
	"bundle":           {"[--prereq] [--config FILE] [--trusted-signer SHA256 ...]", progBundle},
	"deploy":           {"--run-dir DIR --expected-prog-plan-hash SHA256 [--trusted-signer SHA256 ...] [--config FILE] [--package DIR | --plan FILE --capture FILE --freeze-evidence FILE]", progDeploy},
	"report":           {"", progReport},
	"test":             {"OBJECT --config FILE [--side source|target|both] [--production-readonly]", progTest},
	"readonly approve": {"OBJECT --config FILE [--approver NAME] [--reason TEXT]", progReadonlyApprove},
	"differences":      {"", progDifferences},
	"consent":          {"OBJECT (--difference CASE | --testing-strategy RISK | --compiled-only) --approver NAME --reason TEXT", progConsent},
	"waive":            {"OBJECT (--branch ID | --nondeterministic CASE) --reason TEXT", progWaive},
	"twin init":        {"--config FILE", progTwinInit},
	"sandbox init":     {"--config FILE", progSandboxInit},
	"sandbox cleanup":  {"--config FILE [--yes --expected-cleanup-hash SHA256]", progSandboxCleanup},
	"next":             {"[OBJECT] [--as NAME]", progNext},
	"release":          {"OBJECT --claim TOKEN | OBJECT --force CLAIM_ID", progRelease},
	"status":           {"[OBJECT ...] [--limit N]", progStatus},
}

const progUsage = "usage: dbark prog inspect | triage | exclude | workspace init | workspace sample | context | lint | compile | test | differences | consent | readonly approve | review | approve | bundle | deploy | report | waive | twin init | sandbox init | sandbox cleanup | next | release | status [--dir DIR] [--wait DURATION] [--json]"

// progCall is one invocation: its streams, common flags and object names.
type progCall struct {
	ctx            context.Context
	stdin          *os.File
	stdout, stderr io.Writer
	name, usage    string
	args           []string
	flags          *flag.FlagSet
	dir            string
	json           bool
	objects        []string
	progLocks
}

func prog(args []string, stdin *os.File, stdout, stderr io.Writer) int {
	name := ""
	for n := min(2, len(args)); n > 0 && name == ""; n-- {
		if _, ok := progCommands[strings.Join(args[:n], " ")]; ok {
			name, args = strings.Join(args[:n], " "), args[n:]
		}
	}
	cmd, ok := progCommands[name]
	if !ok {
		fmt.Fprintln(stderr, progUsage)
		return Usage
	}
	run := func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		c := &progCall{ctx: ctx, stdin: stdin, stdout: stdout, stderr: stderr, name: name, usage: cmd.usage, args: args, flags: flag.NewFlagSet(name, flag.ContinueOnError)}
		c.flags.SetOutput(io.Discard)
		c.flags.StringVar(&c.dir, "dir", "prog", "prog directory")
		c.flags.BoolVar(&c.json, "json", false, "write one JSON document")
		c.lockFlags()
		c.usageOf = func(name string) string { return progCommands[name].usage }
		defer c.unlock()
		return cmd.run(c)
	}
	if name == "exclude" || name == "consent" || name == "waive" || name == "workspace sample" || name == "approve" || name == "readonly approve" {
		// It waits for a person. An interrupt must end it at once.
		return run(context.Background(), args, stdout, stderr)
	}
	return interruptible(run, args, stdout, stderr)
}

// parse accepts flags before and after object names. Any number of objects
// is given as max < 0.
func (c *progCall) parse(min, max int) bool {
	rest := c.args
	for {
		if c.flags.Parse(rest) != nil {
			return false
		}
		if c.flags.NArg() == 0 {
			break
		}
		c.objects = append(c.objects, c.flags.Arg(0))
		rest = c.flags.Args()[1:]
	}
	return c.dir != "" && c.wait >= 0 && c.wait <= maxWait && len(c.objects) >= min && (max < 0 || len(c.objects) <= max)
}

func (c *progCall) misuse() int {
	claim := " [--claim TOKEN]"
	switch c.name {
	case "approve", "bundle", "deploy", "report":
		claim = ""
	}
	fmt.Fprintf(c.stderr, "usage: dbark prog %s %s%s [--wait DURATION] [--dir DIR] [--json]\n", c.name, c.usage, claim)
	return Usage
}

// emit writes the result as JSON or as short text. Both go to stdout.
func (c *progCall) emit(result any, text string, code int) int {
	var err error
	if c.json {
		err = json.NewEncoder(c.stdout).Encode(result)
	} else {
		_, err = fmt.Fprintln(c.stdout, strings.TrimRight(text, "\n"))
	}
	if err != nil {
		return Unsafe
	}
	return code
}

// fail explains an error without driver text, which can quote SQL.
func (c *progCall) fail(err error, fallback int) int {
	if code, ok := c.refused(err); ok {
		return code
	}
	var verdict *workspace.VerdictError
	for _, known := range []struct {
		err  error
		code int
	}{
		{deploy.ErrEmpty, Blocked}, {deploy.ErrDependency, Blocked}, {deploy.ErrNotReady, Blocked}, {deploy.ErrPrivilege, Blocked},
		{deploy.ErrConflict, Unsafe}, {deploy.ErrAbsent, Recoverable}, {deploy.ErrIncomplete, Blocked},
		{workspace.ErrAmbiguous, Usage}, {workspace.ErrNotInspected, Blocked}, {workspace.ErrNotTriaged, Blocked}, {workspace.ErrNotBound, Blocked},
		{workspace.ErrTooLarge, fallback},
		{workspace.ErrNoWorkspace, Blocked}, {workspace.ErrStale, Blocked}, {workspace.ErrSensitivePermissions, Unsafe}, {progctx.ErrTooLarge, Blocked}, {inventory.ErrUnsupportedSource, Blocked},
		{samples.ErrNoRelations, Blocked}, {samples.ErrLimit, Blocked},
		{sandbox.ErrBreached, Unsafe}, {sandbox.ErrUnknown, Unknown}, {sandbox.ErrNotAdmitted, Blocked}, {sandbox.ErrInUse, Blocked},
		{sandbox.ErrForeign, Blocked}, {sandbox.ErrDependency, Blocked}, {sandbox.ErrUnproven, Blocked}, {sandbox.ErrNotCompiled, Blocked},
		{twin.ErrProduction, Unsafe}, {twin.ErrOther, Unsafe}, {twin.ErrDirty, Unsafe}, {twin.ErrNotRegistered, Blocked}, {twin.ErrIdentity, Blocked},
		{twin.ErrTrigger, Blocked}, {difftest.ErrDML, Blocked}, {twin.ErrProcedure, Blocked}, {twin.ErrFixtures, Blocked}, {difftest.ErrObservation, Blocked},
		{twin.ErrReplica, Blocked}, {twin.ErrDefinition, Blocked}, {twin.ErrTooLarge, Blocked},
		{readonly.ErrApproval, Unsafe}, {readonly.ErrImpure, Unsafe}, {readonly.ErrSuite, Unsafe}, {readonly.ErrProtection, Unsafe},
	} {
		if errors.Is(err, known.err) {
			fmt.Fprintln(c.stderr, known.err)
			return known.code
		}
	}
	if errors.As(err, &verdict) {
		fmt.Fprintln(c.stderr, verdict)
		return Blocked
	}
	if errors.Is(err, artifact.ErrInvalid) {
		fmt.Fprintln(c.stderr, "a file owned by dbark, an identity or an expected hash does not match")
		return Unsafe
	}
	return transferError(c.stderr, err, fallback)
}

// progTimeout bounds one command against a stuck server.
const progTimeout = 3 * time.Minute

// subject is one workspace whose owned files were checked and recomputed.
type subject struct {
	root     *workspace.Root
	space    *workspace.Workspace
	context  progctx.Context
	registry *sandbox.Registry  // nil without a registered sandbox
	twin     *twin.Registration // nil without a registered twin
	dialect  lint.Dialect
	builder  *contextBuilder
	target   []byte
	oversize bool
	inputs   workspace.Inputs
	// peek derives everything in memory. Such a subject needs no lock.
	peek bool
	done func()
}

func (s *subject) Close() {
	if s.space != nil {
		s.space.Close()
	}
	if s.done != nil {
		s.done()
	}
}

// open is the common start of every command about one object. It locks the
// workspace against other writers, verifies the
// directory, derives outline and context again from the inventory, plan and
// profile, and moves the state back if any input changed.
func (c *progCall) open(name string) (*subject, error) {
	root, err := c.openRoot(locks.Shared)
	if err != nil {
		return nil, err
	}
	s := &subject{root: root, done: func() { root.Close() }}
	if err := c.load(s, name); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// openIn is open for a command that goes through many objects. Reading the
// plan and the inventory again for each would take minutes in a large run.
func (c *progCall) openIn(builder *contextBuilder, name string) (*subject, error) {
	s := &subject{root: builder.root, builder: builder, done: func() {}}
	if err := c.load(s, name); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (c *progCall) load(s *subject, name string) error {
	o, err := s.root.Find(name)
	if err != nil {
		return err
	}
	if err := c.lock(o.StableID, locks.Exclusive); err != nil {
		return err
	}
	closeRoot := s.done
	s.done = func() { closeRoot(); c.locks.Release(o.StableID) }
	if s.space, err = s.root.Workspace(o); err != nil {
		return err
	}
	if !c.passive {
		if err := s.space.Admit(c.claim); err != nil {
			return err
		}
	}
	if s.builder == nil {
		if s.builder, err = newContextBuilder(s.root); err != nil {
			return err
		}
	}
	s.dialect = s.builder.dialect
	if s.registry, err = sandbox.Load(s.root); err != nil && !errors.Is(err, sandbox.ErrNotAdmitted) {
		return err
	}
	if s.twin, err = loadTwin(s.root); err != nil {
		return err
	}
	if err := s.refresh(); err != nil {
		return err
	}
	return s.space.Workable()
}

// loadTwin returns nil without a registered twin.
func loadTwin(root *workspace.Root) (*twin.Registration, error) {
	reg, err := twin.Load(root)
	if errors.Is(err, twin.ErrNotRegistered) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &reg, nil
}

// refresh recomputes the owned inputs. A source that changed since the
// workspace was made keeps its old files until workspace init.
func (s *subject) refresh() error {
	var overlay workspace.Inputs
	source, err := s.space.Read(workspace.SourceFile)
	if err != nil {
		return err
	}
	if artifact.SHA256(source) == s.space.Object.Definition.SHA256 && !s.space.SamplesStale() {
		draft, built, err := s.builder.draft(s.space.Object, string(source), s.space.ActiveSampleApproval())
		if err != nil {
			return err
		}
		if s.peek {
			overlay = draft.Overlay()
			s.space.SetSecretScan(built.SecretScan)
		} else if err := s.space.Derive(draft); err != nil {
			return err
		}
		s.context = built
	}
	s.target, err = s.space.Agent(workspace.TargetFile)
	if s.oversize = errors.Is(err, workspace.ErrTooLarge); err != nil && !s.oversize {
		return err
	}
	if s.peek {
		if err := s.digest(overlay); err != nil {
			return err
		}
		return s.space.Assess(s.inputs)
	}
	return s.gather()
}

func (s *subject) gather() error {
	if err := s.digest(nil); err != nil {
		return err
	}
	return s.space.Refresh(s.inputs)
}

func (s *subject) digest(overlay workspace.Inputs) error {
	add := s.registry.Inputs(s.context)
	add[workspace.InTestDependencies] = s.registry.TestDependencies(s.space.Object, s.root.Inventory)
	maps.Copy(add, overlay)
	add[workspace.InCatalog] = strconv.Itoa(review.CatalogVersion)
	add[workspace.InApprovalRules] = strconv.Itoa(review.Version)
	// The result hash belongs to the approval gate. Agents can still
	// diagnose an unapproved test report before it is ready for review.
	// Older decisions do not bind the verification mode. Let Refresh
	// revoke them without trying to decode an incompatible test report.
	if approved := s.space.Evidence["approve"]; approved.Passed && approved.Inputs[workspace.InApprovalRules] == add[workspace.InApprovalRules] {
		add[workspace.InVerificationMode] = approved.Inputs[workspace.InVerificationMode]
		if add[workspace.InVerificationMode] == disposition.Tested {
			var r difftest.Report
			if err := s.space.Result("test", &r); err != nil || !r.ValidHash() {
				return artifact.ErrInvalid
			}
			add[workspace.InResult] = r.ResultHash
		}
	}
	add[workspace.InProfile], add[workspace.InLintRules], add[workspace.InTestRules] = s.root.ProfileID, s.dialect.Rules, difftest.Rules
	target := s.target
	if s.oversize {
		target = []byte("oversize")
	}
	var err error
	s.inputs, err = s.space.Gather(target, add)
	if err == nil {
		s.inputs = s.currentTestInputs()
	}
	return err
}

// stateResult is the part that every object command reports.
type stateResult struct {
	Status   string          `json:"status"`
	StableID string          `json:"stable_id"`
	Name     string          `json:"qualified_name"`
	State    workspace.State `json:"state"`
	Reason   string          `json:"reason,omitempty"`
}

func (s *subject) state(status string) stateResult {
	return stateResult{status, s.space.StableID, s.space.QualifiedName, s.space.State, s.space.Reason}
}

func findingText(list []lint.Finding) string {
	var b strings.Builder
	for _, f := range list {
		fmt.Fprintf(&b, "%s:%d:%d: %s", f.File, f.Line, f.Column, f.Code)
		if f.Name != "" {
			fmt.Fprintf(&b, " %q", f.Name)
		}
		if f.Hint != "" {
			fmt.Fprintf(&b, " (%s)", f.Hint)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// unsupported reports why no stage can run on this object yet.
func (c *progCall) unsupported(s *subject) (int, bool) {
	blockers := append(s.context.Blockers, kindBlocker(s.dialect, s.context.Target.Kind)...)
	if len(blockers) == 0 {
		return OK, false
	}
	text := ""
	for _, b := range blockers {
		text += b.Reason + " " + b.Name + "\n"
	}
	return c.emit(struct {
		stateResult
		Blockers []progctx.Blocker `json:"blockers"`
	}{s.state("blocked"), blockers}, text, Blocked), true
}

func kindBlocker(d lint.Dialect, kind string) []progctx.Blocker {
	if containsString(d.Kinds, kind) {
		return nil
	}
	return []progctx.Blocker{{Reason: "object_kind_not_supported", Name: kind}}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
