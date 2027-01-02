package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/readonly"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/twin"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// testTimeout bounds a whole suite. Single calls have their own limit.
const testTimeout = 15 * time.Minute

type caseLine struct {
	Name       string               `json:"name"`
	Verdict    difftest.Verdict     `json:"verdict"`
	Reason     string               `json:"reason,omitempty"`
	Difference *difftest.Difference `json:"difference,omitempty"`
}

// testResult holds no value of a fixture. Those are in the result file.
type testResult struct {
	stateResult
	Basis             string                     `json:"coverage_basis"`
	Coverage          string                     `json:"coverage"`
	Uncovered         []string                   `json:"uncovered_branches"`
	Defaults          []difftest.DefaultCoverage `json:"defaults"`
	Reasons           []string                   `json:"reasons"`
	Cases             []caseLine                 `json:"cases"`
	Findings          []lint.Finding             `json:"findings"`
	SuiteHash         string                     `json:"test_suite_hash"`
	ResultHash        string                     `json:"test_result_hash"`
	Report            string                     `json:"result_file"`
	SourceSide        string                     `json:"source_side"`
	ReadonlyApproval  string                     `json:"readonly_approval_hash,omitempty"`
	Conditions        *disposition.Conditions    `json:"release_conditions,omitempty"`
	PendingStrategies []string                   `json:"pending_testing_strategies,omitempty"`
}

// both is the only mode whose result can become evidence.
const both = "both"

// Only the operator's explicit route can obtain a production source.
// One-sided tests never resolve the other side's credentials.
func progTest(c *progCall) int {
	path := c.flags.String("config", "", "migration YAML with credentials for the selected test sides")
	side := c.flags.String("side", both, "source or target runs one side as a diagnosis, which never counts as a test")
	production := c.flags.Bool("production-readonly", false, "use this object's approved read-only production source")
	if !c.parse(1, 1) || *path == "" {
		return c.misuse()
	}
	load := map[string]func(string) (config.Config, error){both: config.LoadTests, difftest.SourceOnly: config.LoadTwin, difftest.TargetOnly: config.LoadSandbox}[*side]
	if load == nil {
		fmt.Fprintln(c.stderr, "--side must be source, target or both")
		return Usage
	}
	onSource, onTarget := *side != difftest.TargetOnly, *side != difftest.SourceOnly
	if *production {
		if c.claim != "" {
			return c.refuseReadonly(readonly.ErrApproval)
		}
		if !onSource {
			fmt.Fprintln(c.stderr, "--production-readonly requires --side source or both")
			return Usage
		}
		load = func(path string) (config.Config, error) { return config.LoadReadonlyTests(path, onTarget) }
	}
	cfg, err := load(*path)
	if err != nil {
		if *production {
			return c.refuseReadonly(err)
		}
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	// Fixtures fill tables that every object of the sandbox shares, and the
	// same holds for the twin. One test runs at a time, and no compile.
	if err := c.lock(locks.Sandbox, locks.Exclusive); err != nil {
		return c.fail(err, Unsafe)
	}
	s, err := c.open(c.objects[0])
	if err != nil {
		if *production {
			return c.refuseReadonly(err)
		}
		return c.fail(err, Unsafe)
	}
	defer s.Close()
	var approved *readonly.Session
	if *production {
		approved, err = s.openReadonly(cfg, "")
		if err != nil {
			return c.refuseReadonly(err)
		}
		defer approved.Close()
	}
	if code, stop := c.unsupported(s); stop {
		return code
	}
	if *side == both {
		checked, err := s.lint()
		if err != nil {
			return c.fail(err, Unsafe)
		}
		if checked.Status != "lint_ok" {
			return c.lintResult(s, checked)
		}
	}
	if onTarget && s.registry == nil {
		return c.fail(sandbox.ErrNotAdmitted, Blocked)
	}
	if onSource && !*production && s.twin == nil {
		return c.fail(twin.ErrNotRegistered, Blocked)
	}
	if onTarget && !s.space.State.Reached(workspace.Compiled) {
		fmt.Fprintf(c.stderr, "the object is %s (%s). Run prog compile first\n", s.space.State, s.space.Reason)
		return Blocked
	}
	if onTarget && s.inputs[workspace.InTestDependencies] == "" {
		// Never record a passing test against an incomplete registry.
		return c.fail(sandbox.ErrNotCompiled, Blocked)
	}
	// A diagnosis checks the text again as well, but records nothing. Text
	// that is compiled by its evidence and fails now means forged evidence.
	if *side == difftest.TargetOnly {
		if r, err := s.check(); err != nil || r.Status != "lint_ok" {
			return c.fail(artifact.ErrInvalid, Unsafe)
		}
	}
	var namespace string
	if onTarget {
		namespace = cfg.Programs.Sandbox.Namespace
	}
	t, err := c.trial(s, namespace, onTarget)
	if err != nil {
		if *production {
			return c.refuseReadonly(err)
		}
		return c.fail(err, Unsafe)
	}
	t.production = approved
	suite, waivers, err := s.suite(t.contract)
	if *production && (err != nil || len(t.contract.Tables) != 0 || len(suite.Findings) != 0) {
		return c.refuseReadonly(readonly.ErrSuite)
	}
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if *side != both {
		return c.diagnose(s, t, cfg, suite, *side)
	}
	if !*production {
		s.inputs = s.testInputs(difftest.SourceTwin, "")
	}
	if t.contract.Review, err = s.decisions(); err != nil {
		return c.fail(err, Unsafe)
	}
	if !t.contract.Review.Proposal.Cases(suiteNames(suite)) {
		suite.Findings = append(suite.Findings, lint.Finding{File: workspace.DispositionFile, Line: 1, Column: 1, Code: "unknown_disposition_case"})
	}
	var report difftest.Report
	if len(suite.Findings) > 0 {
		report, err = t.contract.Run(c.ctx, suite, waivers, nil, nil)
	} else {
		ctx, cancel := context.WithTimeout(c.ctx, testTimeout)
		defer cancel()
		box, code := c.openSandbox(ctx, cfg, s.root)
		if code != OK {
			return code
		}
		defer box.Close()
		report, err = c.execute(ctx, s, t, cfg, box, suite, waivers)
	}
	if err != nil {
		return c.fail(err, Blocked)
	}
	report.Inputs = s.testInputs(report.SourceSide, report.ReadonlyApproval)
	if err := s.space.Record("test", report.Passed(), report.Inputs, report); err != nil {
		return c.fail(err, Unsafe)
	}
	// A file that changed meanwhile moves the state back at once.
	if err := s.refresh(); err != nil {
		return c.fail(err, Unsafe)
	}
	return c.testResult(s, report)
}

// trialRunner is a sandbox that can be the target side.
type trialRunner interface {
	Trial(*difftest.Contract) difftest.Side
}

func (c *progCall) execute(ctx context.Context, s *subject, t trial, cfg config.Config, box sandbox.Target, suite difftest.Suite, w difftest.Waivers) (difftest.Report, error) {
	runner, ok := box.(trialRunner)
	if !ok {
		return difftest.Report{}, artifact.ErrInvalid
	}
	fmt.Fprintln(c.stderr, "checking the selected source and the sandbox")
	if err := s.registry.Verify(ctx, box, t.job); err != nil {
		return difftest.Report{}, err
	}
	var source difftest.Side = t.production
	if t.production == nil {
		lab, err := twin.Open(ctx, s.root, *s.twin, *cfg.Programs.Twin, t.contract, t.expected)
		if err != nil {
			return difftest.Report{}, err
		}
		defer lab.Close()
		source = lab
	}
	side := runner.Trial(t.contract)
	fixtures := &procedureFixtures{Side: side, registry: s.registry, box: box, job: t.job}
	if t.contract.Procedure != nil {
		side = fixtures
	}
	report, err := t.contract.Run(ctx, suite, w, source, side)
	if err != nil {
		return report, err
	}
	if err := s.registry.Verify(ctx, box, t.job); err != nil {
		return report, err
	}
	return report, fixtures.bind(s)
}

func (c *progCall) testResult(s *subject, r difftest.Report) int {
	v := testResult{s.state(r.Status), r.Coverage.Basis, r.Coverage.Status, r.Coverage.Uncovered, r.Coverage.Defaults, r.Reasons, []caseLine{}, r.Findings,
		r.SuiteHash, r.ResultHash, workspace.ResultFile("test"), r.SourceSide, r.ReadonlyApproval, nil, r.PendingStrategies}
	if (s.space.Object.Kind == inventory.Procedure || s.space.Object.Kind == inventory.Trigger || s.inputs[workspace.InDisposition] != "") && r.Passed() && len(r.PendingStrategies) == 0 && s.space.State.Reached(workspace.Tested) {
		conditions, err := s.releaseConditions(false)
		if err != nil {
			return c.fail(err, Unsafe)
		}
		v.Conditions = &conditions
	}
	var b strings.Builder
	fmt.Fprintf(&b, "source side %s\n", r.SourceSide)
	if r.ReadonlyApproval != "" {
		fmt.Fprintf(&b, "read-only approval %s\n", r.ReadonlyApproval)
	}
	for _, k := range r.Cases {
		v.Cases = append(v.Cases, caseLine{k.Name, k.Verdict, k.Reason, k.Difference})
		fmt.Fprintf(&b, "%s: %s %s\n", k.Name, k.Verdict, k.Reason)
	}
	for _, risk := range r.PendingStrategies {
		fmt.Fprintf(&b, "testing strategy needs approval for %s\n", risk)
	}
	b.WriteString(findingText(r.Findings))
	for _, k := range r.Coverage.Branches {
		if slices.Contains(r.Coverage.Uncovered, k.ID) {
			fmt.Fprintf(&b, "no case declares branch %s (%s %s, source.sql:%d:%d)\n", k.ID, k.Kind, k.Role, k.Line, k.Column)
		}
	}
	for _, d := range r.Coverage.Defaults {
		if len(d.Cases) == 0 {
			fmt.Fprintf(&b, "no case leaves %s to its default\n", d.Parameter)
		}
	}
	code := OK
	if !r.Passed() {
		code = VerifyFailed
		fmt.Fprintf(&b, "not tested: %s", strings.Join(r.Reasons, ", "))
	} else {
		fmt.Fprintf(&b, "tested, branch coverage is %s", r.Coverage.Basis)
	}
	return c.emit(v, b.String(), code)
}

// suite parses the agent's files and the decisions that hold for the texts
// that are about to run.
func (s *subject) suite(contract *difftest.Contract) (difftest.Suite, difftest.Waivers, error) {
	files, err := s.space.Tests()
	if err != nil {
		return difftest.Suite{}, nil, err
	}
	if files.Hash != s.inputs[workspace.InTests] {
		return difftest.Suite{}, nil, artifact.ErrInvalid // changed since the inputs were gathered
	}
	data, err := s.space.Waivers()
	if err != nil {
		return difftest.Suite{}, nil, err
	}
	waivers, err := difftest.DecodeWaivers(data, s.space.StableID)
	if err != nil {
		return difftest.Suite{}, nil, err
	}
	return contract.Parse(files.Files, files.Strangers, files.Hash), waivers.For(contract.Outline.SourceSHA256, contract.TargetSHA256), nil
}

// trial is everything that one test needs to know besides its cases.
type trial struct {
	contract   *difftest.Contract
	job        sandbox.Job
	expected   twin.Expected
	production *readonly.Session
}

// trial follows every called routine, because a fixture also has to fill the
// tables that only a callee reads.
// Without the target it asks for no compiled object and no sandbox.
func (c *progCall) trial(s *subject, namespace string, onTarget bool) (trial, error) {
	t := trial{expected: twin.Expected{Inventory: s.root.Inventory}}
	k, err := s.contract()
	if err != nil {
		return t, err
	}
	t.contract = k
	jobOf := func(from *subject) (sandbox.Job, error) {
		if !onTarget {
			return sandbox.Job{}, from.space.Workable()
		}
		return c.job(from, namespace)
	}
	if t.job, err = jobOf(s); err != nil {
		return t, err
	}
	t.expected.Routines = []inventory.Object{s.space.Object}
	tables := map[string]bool{}
	add := func(from *subject, job sandbox.Job) error {
		for _, r := range from.context.Relations {
			if tables[r.StableID] {
				continue
			}
			tables[r.StableID] = true
			i := slices.IndexFunc(s.builder.plan.Objects, func(e plan.Entry) bool { return e.StableID == r.StableID })
			if i < 0 {
				return artifact.ErrInvalid
			}
			e := s.builder.plan.Objects[i]
			f, err := fixtureTable(e, r)
			if err != nil {
				return err
			}
			if k.Trigger != nil && s.space.Object.Trigger.TableID == f.StableID {
				k.Trigger.Parent = f
			}
			if r.Kind == sandbox.View {
				t.expected.Views = append(t.expected.Views, e.Object)
				continue
			}
			k.Tables = append(k.Tables, f)
			t.expected.Tables = append(t.expected.Tables, e.Object)
		}
		for _, spec := range job.Tables {
			if !slices.ContainsFunc(t.job.Tables, func(have sandbox.TableSpec) bool { return have.StableID == spec.StableID }) {
				t.job.Tables = append(t.job.Tables, spec)
			}
		}
		for _, spec := range job.Views {
			if !slices.ContainsFunc(t.job.Views, func(have sandbox.ViewSpec) bool { return have.StableID == spec.StableID }) {
				t.job.Views = append(t.job.Views, spec)
			}
		}
		for _, spec := range job.Routines {
			if !slices.ContainsFunc(t.job.Routines, func(have sandbox.RoutineSpec) bool { return have.StableID == spec.StableID }) {
				t.job.Routines = append(t.job.Routines, spec)
			}
		}
		return nil
	}
	clock := map[string]bool{}
	var follow func(from *subject) (bool, error)
	// follow reports whether the source text or anything below reads a clock.
	follow = func(from *subject) (bool, error) {
		job, err := jobOf(from)
		if err != nil {
			return false, err
		}
		if err := add(from, job); err != nil {
			return false, err
		}
		if k.Trigger != nil || from.space.Object.Kind == inventory.Trigger {
			if err := from.triggerMember(k); err != nil {
				return false, err
			}
		}
		if onTarget && from.dialect.ReadsClock(from.target) {
			if from == s && from.dialect.ClockFor != nil {
				k.ClockFor = from.dialect.ClockFor(lint.Input{SQL: from.target, Context: from.context, Functions: from.builder.profile.Functions})
			} else {
				// Callees do not necessarily receive the case's arguments.
				k.TargetClock = true
			}
		}
		known := map[string]bool{qualified(from.space.Object): false} // itself
		for _, r := range from.context.Routines {
			id := r.StableID
			if _, seen := clock[id]; !seen {
				clock[id] = true // holds while a cycle is open
				if !s.root.Exists(id) {
					return false, workspace.ErrNoWorkspace
				}
				// Another agent may hold it. Look at it without writing.
				need, err := s.builder.peek(s.registry, s.twin, id)
				if err != nil {
					return false, err
				}
				reads, err := follow(need)
				if err == nil {
					t.expected.Routines = append(t.expected.Routines, need.space.Object)
				}
				need.Close()
				if err != nil {
					return false, err
				}
				clock[id] = reads
			}
			o, _ := s.root.Inventory.Find(id)
			known[qualified(o)] = clock[id]
		}
		if from == s {
			k.SourceClocks = known
		}
		o, err := from.outline()
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(o.Calls, func(call outline.Call) bool { return difftest.ReadsClock(call, known) }), nil
	}
	_, err = follow(s)
	if err == nil && k.Trigger != nil && (k.Trigger.Parent.StableID == "" || len(k.Trigger.Chain) == 0 || len(k.Tables) == 0) {
		err = twin.ErrTrigger
	}
	return t, err
}

func qualified(o inventory.Object) string { return strings.ToLower(o.Schema + "." + o.Name) }

func (s *subject) outline() (*outline.Outline, error) {
	text, err := s.space.Read(workspace.OutlineFile)
	if err != nil {
		return nil, err
	}
	o, err := outline.Decode(text)
	if err != nil || o.SourceSHA256 != s.space.Object.Definition.SHA256 {
		return nil, artifact.ErrInvalid
	}
	return o, nil
}

// contract describes the call itself. Tables and clocks follow later.
func (s *subject) contract() (*difftest.Contract, error) {
	o, sig, target := s.space.Object, s.space.Object.Signature, s.context.Target
	procedure := o.Kind == inventory.Procedure
	k := &difftest.Contract{StableID: o.StableID, Schema: o.Schema, Name: o.Name, Target: target.Name, TargetSHA256: s.inputs[workspace.InTarget],
		Private: s.space.Privacy != nil && s.space.Privacy.Sensitive}
	if s.twin != nil {
		k.Twin = s.twin.Hash
	}
	if s.registry != nil {
		k.Sandbox = s.registry.Hash
	}
	var err error
	k.Outline, err = s.outline()
	if err != nil {
		return nil, err
	}
	if o.Kind == inventory.Trigger {
		return k, s.triggerContract(k)
	}
	if sig == nil || (sig.Returns == nil) != procedure || (target.Returns == nil) != procedure || len(sig.Parameters) != len(target.Parameters) {
		return nil, artifact.ErrInvalid
	}
	if !procedure {
		k.Returns = difftest.Field{Type: target.Returns.Type, Column: sig.Returns.Column()}
	}
	for i, p := range sig.Parameters {
		t := target.Parameters[i]
		k.Parameters = append(k.Parameters, difftest.Field{Source: strings.TrimPrefix(p.Name, "@"), Target: t.Name, Type: t.Type, Column: p.Column(), HasDefault: p.HasDefault, Output: p.Mode == "inout"})
	}
	if !procedure {
		return k, nil
	}
	src, err := s.space.Read(workspace.SourceFile)
	if err != nil {
		return nil, err
	}
	k.Procedure, err = twin.Procedure(k, o, src)
	if err != nil {
		return nil, err
	}
	if s.registry != nil {
		k.Procedure.Marker = s.registry.TransactionTable().Name
	}
	return k, nil
}

func fixtureTable(e plan.Entry, r progctx.Relation) (difftest.Table, error) {
	t := difftest.Table{StableID: e.StableID, Schema: e.Schema, Name: e.Name, Target: r.Name}
	if len(r.Columns) != len(e.Columns) {
		return t, artifact.ErrInvalid
	}
	for i, col := range e.Columns {
		t.Columns = append(t.Columns, difftest.Field{Source: col.Name, Target: r.Columns[i].Name, Type: r.Columns[i].Type, Column: col,
			Identity: e.Counter != nil && e.Counter.Column == col.Ordinal, Computed: derived(e, col), RowVersion: col.Type == "timestamp" || col.Type == "rowversion"})
	}
	return t, nil
}

func derived(e plan.Entry, col catalog.Column) bool {
	return !e.Writable(col.Ordinal) || col.Generated != nil || slices.Contains(col.Features, "computed")
}
