package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// progCommands maps a subcommand to its handler. Each lives in its own file.
var progCommands = map[string]struct {
	usage string
	run   func(*progCall) int
}{
	"inspect":         {"--config FILE", progInspect},
	"triage":          {"", progTriage},
	"exclude":         {"OBJECT --reason TEXT [--move-to-app TEXT]", progExclude},
	"workspace init":  {"[OBJECT ...] --config FILE [--plan FILE --expected-plan-hash SHA256]", progWorkspaceInit},
	"context":         {"OBJECT", progContext},
	"lint":            {"OBJECT", progLint},
	"compile":         {"OBJECT --config FILE", progCompile},
	"sandbox init":    {"--config FILE", progSandboxInit},
	"sandbox cleanup": {"--config FILE [--yes --expected-cleanup-hash SHA256]", progSandboxCleanup},
}

const progUsage = "usage: dbark prog inspect | triage | exclude | workspace init | context | lint | compile | sandbox init | sandbox cleanup [--dir DIR] [--json]"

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
		return cmd.run(c)
	}
	if name == "exclude" {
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
	return c.dir != "" && len(c.objects) >= min && (max < 0 || len(c.objects) <= max)
}

func (c *progCall) misuse() int {
	fmt.Fprintf(c.stderr, "usage: dbark prog %s %s [--dir DIR] [--json]\n", c.name, c.usage)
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
	var verdict *workspace.VerdictError
	for _, known := range []struct {
		err  error
		code int
	}{
		{workspace.ErrAmbiguous, Usage}, {workspace.ErrNotInspected, Blocked}, {workspace.ErrNotTriaged, Blocked}, {workspace.ErrNotBound, Blocked},
		{workspace.ErrNoWorkspace, Blocked}, {workspace.ErrStale, Blocked}, {progctx.ErrTooLarge, Blocked}, {inventory.ErrUnsupportedSource, Blocked},
		{sandbox.ErrBreached, Unsafe}, {sandbox.ErrUnknown, Unknown}, {sandbox.ErrNotAdmitted, Blocked}, {sandbox.ErrInUse, Blocked},
		{sandbox.ErrForeign, Blocked}, {sandbox.ErrDependency, Blocked}, {sandbox.ErrUnproven, Blocked},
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
	registry *sandbox.Registry // nil without a registered sandbox
	dialect  lint.Dialect
	builder  *contextBuilder
	target   []byte
	oversize bool
	inputs   workspace.Inputs
}

func (s *subject) Close() {
	s.space.Close()
	s.root.Close()
}

// open is the common start of every command about one object. It verifies the
// directory, derives outline and context again from the inventory, plan and
// profile, and moves the state back if any input changed.
func (c *progCall) open(name string) (*subject, error) {
	root, err := workspace.Open(c.dir)
	if err != nil {
		return nil, err
	}
	s := &subject{root: root}
	if err := s.load(name); err != nil {
		if s.space != nil {
			s.space.Close()
		}
		root.Close()
		return nil, err
	}
	return s, nil
}

func (s *subject) load(name string) error {
	o, err := s.root.Find(name)
	if err != nil {
		return err
	}
	if s.space, err = s.root.Workspace(o); err != nil {
		return err
	}
	if s.builder, err = newContextBuilder(s.root); err != nil {
		return err
	}
	s.dialect = s.builder.dialect
	if s.registry, err = sandbox.Load(s.root); err != nil && !errors.Is(err, sandbox.ErrNotAdmitted) {
		return err
	}
	if err := s.refresh(); err != nil {
		return err
	}
	return s.space.Workable()
}

// refresh recomputes the owned inputs. A source that changed since the
// workspace was made keeps its old files until workspace init.
func (s *subject) refresh() error {
	source, err := s.space.Read(workspace.SourceFile)
	if err != nil {
		return err
	}
	if artifact.SHA256(source) == s.space.Object.Definition.SHA256 {
		draft, built, err := s.builder.draft(s.space.Object, string(source))
		if err != nil {
			return err
		}
		if err := s.space.Derive(draft); err != nil {
			return err
		}
		s.context = built
	}
	s.target, err = s.space.Agent(workspace.TargetFile)
	if s.oversize = errors.Is(err, workspace.ErrTooLarge); err != nil && !s.oversize {
		return err
	}
	return s.gather()
}

func (s *subject) gather() error {
	add := s.registry.Inputs(s.context)
	add[workspace.InProfile], add[workspace.InLintRules] = s.root.ProfileID, s.dialect.Rules
	target := s.target
	if s.oversize {
		target = []byte("oversize")
	}
	var err error
	if s.inputs, err = s.space.Gather(target, add); err != nil {
		return err
	}
	return s.space.Refresh(s.inputs)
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
	blockers := s.context.Blockers
	if !containsString(s.dialect.Kinds, s.context.Target.Kind) {
		blockers = append(blockers, progctx.Blocker{Reason: "object_kind_not_supported", Name: s.context.Target.Kind})
	}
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

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
