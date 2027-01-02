package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/plan"
)

// The terminal interface only collects approvals and displays artifacts.
// Every stage still runs through the same commands and gates as the CLI.
func interactive(args []string, stdin *os.File, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("tui", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var in inputs
	f.StringVar(&in.config, "config", "migration.yaml", "runtime configuration")
	f.StringVar(&in.work, "work-dir", "", "private workflow directory")
	f.StringVar(&in.proof, "freeze-evidence", "freeze.json", "current freeze evidence")
	f.StringVar(&in.archive, "package-out", "", "optional complete package")
	if f.Parse(args) != nil || f.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: dbark tui [--work-dir DIR] [--config FILE] [--freeze-evidence FILE] [--package-out DIR]")
		return Usage
	}
	out, ok := stdout.(*os.File)
	if !ok || !term.IsTerminal(out.Fd()) || !term.IsTerminal(stdin.Fd()) {
		fmt.Fprintln(stderr, "tui requires an interactive terminal. Use migrate for scripts")
		return Usage
	}
	p := tea.NewProgram(newUI(in, runStage), tea.WithInput(stdin), tea.WithOutput(out), tea.WithoutSignalHandler())
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		for s := range signals {
			p.Send(signalMsg{s})
		}
	}()
	last, err := p.Run()
	if err != nil {
		fmt.Fprintln(stderr, "terminal interface failed. Inspect status before continuing")
		return Unsafe
	}
	m := last.(*ui)
	m.farewell(stderr)
	return m.code
}

func runStage(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	switch args[0] {
	case "migrate":
		return migrate(ctx, args[1:], stdout, stderr)
	case "verify":
		return verifyRun(ctx, args[1:], stdout, stderr)
	default:
		return recovery(ctx, args, stdout, stderr)
	}
}

type inputs struct{ config, work, proof, archive string }

func (in inputs) runDir() string { return filepath.Join(in.work, "run") }

// outcome is the part of each command's JSON result that drives the workflow.
type outcome struct {
	migrationResult
	Target load.Progress `json:"target"`
}

// job is one invocation. Diagnostics arrive from worker goroutines and are
// collected here until the next refresh.
type job struct {
	name    string
	started time.Time
	control *operation.Control

	mu      sync.Mutex
	partial []byte
	lines   []string
}

func (j *job) Write(b []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.partial = append(j.partial, b...)
	for {
		line, rest, ok := bytes.Cut(j.partial, []byte("\n"))
		if !ok {
			return len(b), nil
		}
		j.partial = rest
		// The display reads the same counters directly.
		if !bytes.HasPrefix(line, []byte("progress read_rows=")) {
			j.lines = append(j.lines, string(line))
		}
	}
}

func (j *job) drain() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	lines := j.lines
	j.lines = nil
	return lines
}

type (
	signalMsg struct{ os.Signal }
	tickMsg   struct{ job *job }
	doneMsg   struct {
		job    *job
		code   int
		output []byte
	}
)

const refresh = 200 * time.Millisecond

func tick(j *job) tea.Cmd {
	return tea.Tick(refresh, func(time.Time) tea.Msg { return tickMsg{j} })
}

// Workflow positions shown in the side panel.
const (
	stepInspect = iota
	stepPlan
	stepApprovePlan
	stepCapture
	stepApproveCapture
	stepConfirm
	stepLoad
	stepVerify
	stepEnd
)

type stepState int

const (
	pending stepState = iota
	running
	waiting
	failed
)

type promptKind int

const (
	noPrompt promptKind = iota
	promptPlan
	promptCapture
	promptWrite
	promptResume
)

const (
	tabSummary = iota
	tabObjects
	tabDDL
	tabResult
	tabLog
	tabCount
)

type ui struct {
	in  inputs
	run command
	cfg config.Config

	setup  bool
	fields [4]textField
	focus  int

	prompt promptKind
	answer textField
	notice string

	job      *job
	stopping bool
	code     int
	last     outcome
	ran      string
	output   string
	log      []string
	recent   int // Log lines that belong to the latest invocation.

	step  int
	state stepState
	// Approvals belong to this session only. Each comes from a prompt.
	planHash, captureHash string
	plan                  *plan.Plan
	ddl                   string
	header                *capture.Header

	tab, offset   int
	width, height int
	body          []string
	wrapped       [tabCount]wrapped
	quitting      bool
}

func newUI(in inputs, run command) *ui {
	m := &ui{in: in, run: run, width: 80, height: 24}
	for i, v := range []string{in.config, in.work, in.proof, in.archive} {
		m.fields[i].set(v)
	}
	m.focus = 1
	m.setup = true
	if in.work != "" {
		m.begin()
	}
	m.rebuild()
	return m
}

// begin validates the setup form without opening a connection.
func (m *ui) begin() {
	m.in = inputs{m.fields[0].trimmed(), m.fields[1].trimmed(), m.fields[2].trimmed(), m.fields[3].trimmed()}
	if m.in.config == "" || m.in.work == "" || m.in.proof == "" {
		m.notice = "configuration, work directory and freeze evidence are required"
		return
	}
	// Status never needs the source. Resume and verify load the configuration
	// again and check its credential themselves.
	var c config.Config
	var err error
	if m.hasRun() {
		c, err = config.LoadOffline(m.in.config)
	} else {
		c, err = migrationConfig(m.in.config, m.in.archive)
	}
	if err != nil {
		m.notice = err.Error()
		return
	}
	if !plan.Supports(c.Source.Kind, c.Target.Kind) {
		m.notice = "unsupported source and target combination"
		return
	}
	m.cfg, m.setup, m.notice = c, false, ""
	m.step, m.state = stepInspect, pending
	if m.hasRun() {
		m.step, m.state = stepLoad, waiting
	}
}

// An existing run is never replaced. Any other error also hides the start
// action, because the directory cannot be shown to be free.
func (m *ui) hasRun() bool {
	_, err := os.Lstat(m.in.runDir())
	return !errors.Is(err, os.ErrNotExist)
}

func (m *ui) Init() tea.Cmd { return nil }

func (m *ui) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case signalMsg:
		cmd = m.interrupt(msg.Signal != os.Interrupt)
	case tickMsg:
		if msg.job != m.job {
			return m, nil
		}
		m.collect()
		m.follow()
		cmd = tick(m.job)
	case doneMsg:
		if msg.job != m.job {
			return m, nil
		}
		m.finish(msg.code, msg.output)
	case tea.PasteMsg:
		if f := m.input(); f != nil {
			f.insert(msg.Content)
		}
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			cmd = m.interrupt(false)
		} else {
			cmd = m.key(msg)
		}
	default:
		return m, nil
	}
	m.rebuild()
	return m, cmd
}

// The first interrupt stops new chunks and leaves active transactions a grace
// period. The second abandons them. Only the target can tell what committed.
func (m *ui) interrupt(force bool) tea.Cmd {
	if m.job != nil && !m.stopping && !force {
		m.stopping = true
		m.job.control.Interrupt(3 * time.Second)
		m.notice = "stopping new chunks, active transactions have 3s. Press ctrl+c again to force exit"
		return nil
	}
	if m.job != nil || force {
		m.code = Interrupted
	}
	m.quitting = true
	return tea.Quit
}

func (m *ui) input() *textField {
	switch {
	case m.setup:
		return &m.fields[m.focus]
	case m.prompt != noPrompt:
		return &m.answer
	}
	return nil
}

func (m *ui) key(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if m.setup {
		switch key {
		case "esc":
			m.quitting = true
			return tea.Quit
		case "tab", "down":
			m.focus = (m.focus + 1) % len(m.fields)
		case "shift+tab", "up":
			m.focus = (m.focus + len(m.fields) - 1) % len(m.fields)
		case "enter":
			m.begin()
		default:
			m.fields[m.focus].key(msg)
		}
		return nil
	}
	if m.prompt != noPrompt {
		switch key {
		case "esc":
			m.prompt, m.notice, m.offset = noPrompt, "", 0
		case "enter":
			return m.confirm()
		case "up", "down", "pgup", "pgdown":
			m.scroll(key)
		default:
			m.answer.key(msg)
		}
		return nil
	}
	switch key {
	case "tab", "right":
		m.show((m.tab + 1) % tabCount)
	case "shift+tab", "left":
		m.show((m.tab + tabCount - 1) % tabCount)
	case "1", "2", "3", "4", "5":
		m.show(int(key[0] - '1'))
	default:
		m.scroll(key)
	}
	if m.job != nil {
		return nil
	}
	switch key {
	case "q":
		m.quitting = true
		return tea.Quit
	case "enter":
		return m.advance()
	case "s", "r", "v":
		if !m.hasRun() {
			m.notice = "no run to inspect yet"
			return nil
		}
		switch key {
		case "s":
			return m.start("status", "--config", m.in.config, "--run-dir", m.in.runDir())
		case "r":
			m.ask(promptResume)
		case "v":
			return m.start("verify", m.runArgs()...)
		}
	}
	return nil
}

// rebuild keeps the offset within the content.
func (m *ui) scroll(key string) {
	page := max(1, m.bodyHeight()-1)
	switch key {
	case "up", "k":
		m.offset--
	case "down", "j":
		m.offset++
	case "pgup":
		m.offset -= page
	case "pgdown", "space":
		m.offset += page
	case "home", "g":
		m.offset = 0
	case "end", "G":
		m.offset = len(m.body)
	}
}

func (m *ui) show(tab int) { m.tab, m.offset = tab, 0 }

func (m *ui) ask(kind promptKind) {
	m.prompt, m.notice, m.offset = kind, "", 0
	m.answer.set("")
}

// advance performs the next step that the current evidence permits. It never
// resumes an existing run implicitly.
func (m *ui) advance() tea.Cmd {
	switch {
	case m.hasRun():
		return m.start("status", "--config", m.in.config, "--run-dir", m.in.runDir())
	case m.planHash == "" && m.last.Status == "PLAN_APPROVAL_REQUIRED" && m.plan != nil:
		m.ask(promptPlan)
	case m.planHash != "" && m.captureHash == "" && m.last.Status == "CAPTURE_APPROVAL_REQUIRED" && m.header != nil:
		m.ask(promptCapture)
	case m.planHash != "" && m.captureHash != "" && m.plan != nil:
		m.ask(promptWrite)
	default:
		return m.migrate()
	}
	return nil
}

// An approver may hand over the digest separately, so a full paste is
// compared as a whole. Eight digits are the minimum to approve by eye.
func matchesDigest(answer, digest string) bool {
	return len(answer) >= 8 && len(digest) == 64 && strings.HasPrefix(digest, strings.ToLower(answer))
}

func (m *ui) confirm() tea.Cmd {
	answer := m.answer.trimmed()
	kind := m.prompt
	switch kind {
	case promptPlan:
		if !matchesDigest(answer, m.plan.PlanHash) {
			m.notice = "does not match the displayed plan_hash"
			return nil
		}
		m.planHash = m.plan.PlanHash
	case promptCapture:
		if !matchesDigest(answer, m.header.CaptureHash) {
			m.notice = "does not match the displayed capture_hash"
			return nil
		}
		m.captureHash = m.header.CaptureHash
		m.step, m.state = stepConfirm, waiting
	case promptWrite:
		if answer != m.plan.Target.Namespace {
			m.notice = "does not match the target namespace"
			return nil
		}
	case promptResume:
		if answer != "resume" {
			m.notice = "type resume to continue, or esc to cancel"
			return nil
		}
	}
	m.prompt, m.notice = noPrompt, ""
	switch kind {
	case promptPlan:
		return m.migrate()
	case promptWrite:
		return m.migrate("--yes")
	case promptResume:
		return m.start("resume", m.runArgs()...)
	}
	m.show(tabSummary)
	return nil
}

func (m *ui) runArgs() []string {
	args := []string{"--config", m.in.config, "--run-dir", m.in.runDir()}
	if m.in.archive != "" {
		return append(args, "--package", m.in.archive)
	}
	return append(args, "--freeze-evidence", m.in.proof)
}

func (m *ui) migrate(extra ...string) tea.Cmd {
	args := []string{"--work-dir", m.in.work, "--config", m.in.config, "--freeze-evidence", m.in.proof}
	if m.in.archive != "" {
		args = append(args, "--package-out", m.in.archive)
	}
	if m.planHash != "" {
		args = append(args, "--expected-plan-hash", m.planHash)
	}
	if m.captureHash != "" {
		args = append(args, "--expected-capture-hash", m.captureHash)
	}
	return m.start("migrate", append(args, extra...)...)
}

func (m *ui) start(name string, args ...string) tea.Cmd {
	j := &job{name: name, started: time.Now()}
	ctx, control := operation.Start(context.Background(), j)
	j.control = control
	m.job, m.stopping, m.notice, m.recent = j, false, "", 0
	m.log = append(m.log, "$ dbark "+name+" "+strings.Join(args, " "))
	switch name {
	case "migrate":
		m.state = running
	case "resume":
		m.step, m.state = stepLoad, running
	case "verify":
		m.step, m.state = stepVerify, running
	}
	m.show(tabSummary)
	run := m.run
	return tea.Batch(tick(j), func() tea.Msg {
		var output bytes.Buffer
		code := run(ctx, append([]string{name}, args...), &output, control)
		select {
		case <-operation.Stopping(ctx):
			code = Interrupted
		default:
		}
		control.Close()
		return doneMsg{j, code, output.Bytes()}
	})
}

const maxLog = 2000

func (m *ui) collect() {
	lines := m.job.drain()
	m.recent += len(lines)
	m.log = append(m.log, lines...)
	if extra := len(m.log) - maxLog; extra > 0 {
		m.log = append([]string(nil), m.log[extra:]...)
	}
}

// follow moves the side panel while migrate runs through several stages.
func (m *ui) follow() {
	if m.job.name == "migrate" {
		if s := m.job.control.Snapshot().Stage; s != "" {
			m.step = stageStep(s)
		}
	}
}

func stageStep(stage string) int {
	switch stage {
	case "plan":
		return stepPlan
	case "capture":
		return stepCapture
	case "apply":
		return stepLoad
	case "verify":
		return stepVerify
	}
	return stepInspect
}

func (m *ui) finish(code int, output []byte) {
	m.collect()
	m.follow()
	name := m.job.name
	m.log = append(m.log, fmt.Sprintf("exit %d", code))
	m.recent++
	m.job, m.stopping, m.notice, m.code, m.ran = nil, false, "", code, name
	m.last, m.output = outcome{}, ""
	if len(output) > 0 {
		if json.Unmarshal(output, &m.last) != nil {
			m.last = outcome{}
		}
		var pretty bytes.Buffer
		if json.Indent(&pretty, output, "", "  ") == nil {
			m.output = pretty.String()
		}
	}
	// Rejected artifacts invalidate what was approved from this screen.
	if code == Unsafe {
		m.planHash, m.captureHash = "", ""
	}
	if name == "migrate" {
		m.review()
	}
	m.settle(name, code)
	// Never ask for approval of something that cannot be displayed.
	if m.step == stepApprovePlan && m.plan == nil || m.step == stepApproveCapture && m.header == nil {
		m.state, m.notice = failed, "cannot read back the artifact to approve"
	}
	m.show(tabSummary)
}

func (m *ui) settle(name string, code int) {
	if name == "migrate" && m.last.Stage != "" {
		m.step = stageStep(m.last.Stage)
	}
	m.state = failed
	switch m.last.Status {
	case "PLAN_APPROVAL_REQUIRED":
		m.step, m.state = stepApprovePlan, waiting
	case "CAPTURE_APPROVAL_REQUIRED":
		m.step, m.state = stepApproveCapture, waiting
	case "CONFIRMATION_REQUIRED":
		m.step, m.state = stepConfirm, waiting
	case "DATA_LOADED":
		if code == OK {
			m.step, m.state = stepVerify, waiting
		}
	case "READY_FOR_CUTOVER", "SAMPLED", "WRITES_OPEN":
		if code == OK {
			m.step, m.state = stepEnd, pending
		}
	case "PREPARING", "LOADING", "PAUSED", "RECOVERY_REQUIRED":
		m.step = stepLoad
		if code == OK {
			m.state = waiting
		}
	case "VERIFYING", "BLOCKED":
		if code == OK {
			m.step, m.state = stepVerify, waiting
		}
	}
}

// review loads what the operator is asked to approve. plan.Read checks the
// digest, the rendered DDL and the document together.
func (m *ui) review() {
	m.plan, m.ddl, m.header = nil, "", nil
	if m.last.PlanHash == "" {
		return
	}
	dir := filepath.Join(m.in.work, "plan")
	p, err := plan.Read(filepath.Join(dir, "plan.json"), m.last.PlanHash)
	if err != nil {
		return
	}
	ddl, err := p.DDL()
	if err != nil {
		return
	}
	m.plan, m.ddl = &p, string(ddl)
	if m.last.CaptureHash == "" {
		return
	}
	// migrate has just authenticated this envelope with the artifact key.
	data, err := artifact.ReadFile(filepath.Join(m.in.work, "capture.json"), 64<<20)
	var h capture.Header
	if err == nil && json.Unmarshal(data, &h) == nil && h.CaptureHash == m.last.CaptureHash {
		m.header = &h
	}
}

// farewell leaves the approval digests in the scrollback. The alternate
// screen disappears together with everything that was shown on it.
func (m *ui) farewell(w io.Writer) {
	if m.setup {
		return
	}
	if m.code == Interrupted {
		fmt.Fprintln(w, "interrupted. Inspect status before resuming")
	}
	if m.last.Status != "" {
		fmt.Fprintln(w, "status="+clean(m.last.Status))
	}
	if m.plan != nil {
		fmt.Fprintln(w, "plan_hash="+m.plan.PlanHash)
	}
	if m.header != nil {
		fmt.Fprintln(w, "capture_hash="+m.header.CaptureHash)
	}
	fmt.Fprintln(w, "work_dir="+clean(m.in.work))
}
