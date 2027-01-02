package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"go.yaml.in/yaml/v3"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

const captureDigest = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

// stages stands in for the commands and records how they were invoked.
type stages struct {
	t     *testing.T
	work  string
	plan  plan.Plan
	calls [][]string
	next  func(args []string) (int, outcome)
}

func (s *stages) run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	s.calls = append(s.calls, args)
	code, result := s.next(args)
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		s.t.Error(err)
	}
	return code
}

func (s *stages) reply(code int, status, stage string) {
	s.next = func([]string) (int, outcome) {
		var o outcome
		o.Status, o.Stage, o.PlanHash = status, stage, s.plan.PlanHash
		if stage == "capture" || stage == "apply" || stage == "verify" {
			o.CaptureHash = captureDigest
		}
		o.ReadyForCutover = status == "READY_FOR_CUTOVER"
		return code, o
	}
}

func fixture(t *testing.T, table string) (*stages, *ui) {
	t.Helper()
	path := filepath.Join("..", "..", "examples", "migration.yaml")
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := catalog.Seal(catalog.Snapshot{
		Source: catalog.Source{Kind: "sqlserver", ServerFingerprint: "source", Database: "db", ProductVersion: "16", Schemas: c.Source.Schemas},
		Objects: []catalog.Object{{Schema: "dbo", Name: table, Kind: "table", Structure: catalog.Structure{
			Columns:    []catalog.Column{{Ordinal: 1, Name: "i", Type: "int", MaxBytes: 4, Precision: 10}},
			PrimaryKey: []string{"i"},
		}}}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Build(inv, c, r)
	if err != nil {
		t.Fatal(err)
	}
	s := &stages{t: t, work: t.TempDir(), plan: p}
	if err := p.Publish(filepath.Join(s.work, "plan")); err != nil {
		t.Fatal(err)
	}
	header, err := json.Marshal(capture.Header{CaptureHash: captureDigest, PlanHash: p.PlanHash, Level: "frozen_writes"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.work, "capture.json"), header, 0600); err != nil {
		t.Fatal(err)
	}
	m := newUI(inputs{config: path, work: s.work, proof: "freeze.json"}, s.run)
	if m.setup {
		t.Fatal(m.notice)
	}
	return s, m
}

// press delivers a key and completes the invocation it starts, if any.
func press(t *testing.T, m *ui, key tea.KeyPressMsg) {
	t.Helper()
	_, cmd := m.Update(key)
	if cmd == nil || m.job == nil {
		return
	}
	for _, c := range cmd().(tea.BatchMsg) {
		if done, ok := c().(doneMsg); ok {
			m.Update(done)
		}
	}
	if m.job != nil {
		t.Fatal("invocation did not finish")
	}
}

func enter(t *testing.T, m *ui) { t.Helper(); press(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}) }

func letter(t *testing.T, m *ui, r rune) {
	t.Helper()
	press(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
}

func answer(t *testing.T, m *ui, s string) {
	t.Helper()
	press(t, m, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	m.Update(tea.PasteMsg{Content: s})
	enter(t, m)
}

func screen(m *ui) string { return ansi.Strip(m.View().Content) }

func TestTUIApprovals(t *testing.T) {
	s, m := fixture(t, "orders")
	count := func(n int) []string {
		t.Helper()
		if len(s.calls) != n {
			t.Fatalf("expected %d invocations, got %q", n, s.calls)
		}
		return s.calls[n-1]
	}
	s.reply(Blocked, "PLAN_APPROVAL_REQUIRED", "plan")
	enter(t, m)
	if args := count(1); args[0] != "migrate" || slices.Contains(args, "--yes") || slices.Contains(args, "--expected-plan-hash") {
		t.Fatal("first invocation carried an approval", args)
	}
	enter(t, m)
	for _, wrong := range []string{"", s.plan.PlanHash[:7], strings.Repeat("0", 64), s.plan.PlanHash + "0", "yes"} {
		answer(t, m, wrong)
	}
	count(1)
	s.reply(Blocked, "CAPTURE_APPROVAL_REQUIRED", "capture")
	answer(t, m, " "+strings.ToUpper(s.plan.PlanHash[:8])+"\n")
	if args := count(2); !slices.Contains(args, s.plan.PlanHash) || slices.Contains(args, "--yes") || slices.Contains(args, "--expected-capture-hash") {
		t.Fatal("wrong plan approval", args)
	}
	enter(t, m)
	answer(t, m, s.plan.PlanHash)
	count(2)
	answer(t, m, captureDigest)
	count(2)
	if m.step != stepConfirm || m.prompt != noPrompt {
		t.Fatal("capture approval must not write to the target")
	}
	enter(t, m)
	answer(t, m, "migration_target")
	answer(t, m, "yes")
	count(2)
	// A refused preflight must ask for the target again.
	s.reply(Blocked, "FAILED", "apply")
	answer(t, m, "MIGRATION_TARGET")
	if args := count(3); !slices.Contains(args, "--yes") || !slices.Contains(args, captureDigest) || !slices.Contains(args, s.plan.PlanHash) {
		t.Fatal("wrong confirmation", args)
	}
	enter(t, m)
	count(3)
	s.reply(OK, "READY_FOR_CUTOVER", "verify")
	answer(t, m, "MIGRATION_TARGET")
	count(4)
	if m.step != stepEnd || m.code != OK || !strings.Contains(screen(m), "READY_FOR_CUTOVER") {
		t.Fatal(screen(m))
	}
}

func TestTUIDiscardsApprovalsOnMismatch(t *testing.T) {
	s, m := fixture(t, "orders")
	s.reply(Blocked, "PLAN_APPROVAL_REQUIRED", "plan")
	enter(t, m)
	enter(t, m)
	s.reply(Unsafe, "FAILED", "capture")
	answer(t, m, s.plan.PlanHash)
	enter(t, m)
	if len(s.calls) != 3 || slices.Contains(s.calls[2], "--expected-plan-hash") || m.planHash != "" {
		t.Fatal("kept an approval for rejected artifacts", s.calls)
	}
	// An artifact that cannot be read back is never offered for approval.
	if err := os.WriteFile(filepath.Join(s.work, "plan", "ddl.sql"), []byte("DROP"), 0600); err != nil {
		t.Fatal(err)
	}
	s.reply(Blocked, "PLAN_APPROVAL_REQUIRED", "plan")
	enter(t, m)
	enter(t, m)
	if m.prompt != noPrompt || m.state != failed {
		t.Fatal("offered an unreadable plan")
	}
}

func TestTUIExistingRun(t *testing.T) {
	s, m := fixture(t, "orders")
	letter(t, m, 'r')
	if len(s.calls) != 0 || m.prompt != noPrompt {
		t.Fatal("resumed without a run")
	}
	if err := os.Mkdir(filepath.Join(s.work, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	s.next = func(args []string) (int, outcome) {
		var o outcome
		o.Status = "RECOVERY_REQUIRED"
		return OK, o
	}
	enter(t, m)
	if len(s.calls) != 1 || s.calls[0][0] != "status" || !strings.Contains(screen(m), "RECOVERY_REQUIRED") {
		t.Fatal("an existing run must only be observed", s.calls)
	}
	letter(t, m, 'r')
	answer(t, m, "y")
	if len(s.calls) != 1 {
		t.Fatal("resumed without confirmation")
	}
	answer(t, m, "resume")
	letter(t, m, 'v')
	if len(s.calls) != 3 || s.calls[1][0] != "resume" || s.calls[2][0] != "verify" {
		t.Fatal("wrong recovery commands", s.calls)
	}
}

// The source may be gone by the time a run is observed. Only resume and verify
// need its credential, and they check it themselves.
func TestTUIOpensExistingRunWithoutSource(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "migration.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	source := doc["source"].(map[string]any)
	delete(source, "dsn_env")
	source["dsn_file"] = "missing.dsn"
	if data, err = yaml.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	path := filepath.Join(work, "migration.yaml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	s := &stages{t: t, work: work}
	s.reply(OK, "LOADING", "")
	in := inputs{config: path, work: work, proof: "freeze.json"}
	if m := newUI(in, s.run); !m.setup || m.notice == "" {
		t.Fatal("a new run must require the source credential")
	}
	if err := os.Mkdir(in.runDir(), 0700); err != nil {
		t.Fatal(err)
	}
	m := newUI(in, s.run)
	if m.setup {
		t.Fatal(m.notice)
	}
	letter(t, m, 's')
	if len(s.calls) != 1 || s.calls[0][0] != "status" || m.code != OK {
		t.Fatal("status was not available", s.calls)
	}
	// A command that is refused before it starts reports no status.
	m.run = runStage
	letter(t, m, 'v')
	if out := screen(m); m.code == OK || !strings.Contains(out, "verify stopped with exit code") || strings.Contains(out, ". verify stopped") {
		t.Fatal(out)
	}
}

func TestTUIInterrupt(t *testing.T) {
	_, m := fixture(t, "orders")
	release := make(chan struct{})
	m.run = func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		leave, err := operation.Begin(ctx)
		if err != nil {
			t.Error(err)
			return Unsafe
		}
		defer leave()
		operation.Stage(ctx, "apply")
		operation.Confirmed(ctx, 42)
		io.WriteString(stderr, "working\n")
		<-release
		return OK
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	done := make(chan tea.Msg, 1)
	batch := cmd().(tea.BatchMsg)
	go func() { done <- batch[1]() }()
	for m.job.control.Snapshot().Confirmed == 0 {
		time.Sleep(time.Millisecond)
	}
	m.Update(tickMsg{m.job})
	if out := screen(m); m.step != stepLoad || !strings.Contains(out, "committed rows  42") || strings.Contains(out, "%") {
		t.Fatal(out)
	}
	letter(t, m, 'q')
	stop := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	m.Update(stop)
	if m.quitting || !m.stopping || m.notice == "" {
		t.Fatal("first interrupt must wait for active transactions")
	}
	m.Update(stop)
	if !m.quitting || m.code != Interrupted {
		t.Fatal("second interrupt must leave immediately")
	}
	close(release)
	if d := (<-done).(doneMsg); d.code != Interrupted {
		t.Fatal("interrupted work reported success", d.code)
	}
}

func TestTUIInterruptedRunKeepsNoStaleNotice(t *testing.T) {
	s, m := fixture(t, "orders")
	s.next = func([]string) (int, outcome) {
		m.interrupt(false)
		return OK, outcome{}
	}
	enter(t, m)
	if out := screen(m); m.code != Interrupted || m.state != failed || strings.Contains(out, "ctrl+c") || !strings.Contains(out, "Interrupted") {
		t.Fatal(out)
	}
}

func TestTUIEscapesUntrustedText(t *testing.T) {
	s, m := fixture(t, "a\x1b[2J\u202eb")
	s.reply(Blocked, "PLAN_APPROVAL_REQUIRED", "plan")
	enter(t, m)
	for tab := range tabCount {
		letter(t, m, rune('1'+tab))
		for _, line := range m.body {
			if plain := ansi.Strip(line); strings.ContainsFunc(plain, hidden) || strings.Contains(line, "\x1b[2J") {
				t.Fatalf("raw control text in tab %d: %q", tab, line)
			}
		}
	}
	letter(t, m, '2')
	if !strings.Contains(strings.Join(m.body, ""), "<U+001B>") {
		t.Fatal("hidden character was not disclosed")
	}
}

func TestTUIKeepsInputVisible(t *testing.T) {
	s, m := fixture(t, "orders")
	s.reply(Blocked, "PLAN_APPROVAL_REQUIRED", "plan")
	enter(t, m)
	letter(t, m, 'G')
	enter(t, m)
	m.Update(tea.PasteMsg{Content: "typed"})
	for _, size := range [][2]int{{120, 40}, {72, 12}, {71, 9}, {40, 6}, {40, 3}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		if out := screen(m); !strings.Contains(out, "> typed") {
			t.Fatalf("%v: answer is hidden\n%s", size, out)
		}
	}
	// The explanation opens at its first line and every line can be reached.
	m.Update(tea.WindowSizeMsg{Width: 72, Height: 12})
	out := screen(m)
	if !strings.Contains(out, "Approve this plan") {
		t.Fatal(out)
	}
	for range len(m.body) {
		press(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
		out += screen(m)
	}
	if !strings.Contains(out, "received from the") || !strings.Contains(screen(m), "> typed") {
		t.Fatal(out)
	}
	m.prompt, m.setup = noPrompt, true
	for _, size := range [][2]int{{72, 12}, {30, 9}, {20, 9}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for range len(m.fields) {
			press(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
			if out := screen(m); !strings.Contains(out, "> ") {
				t.Fatalf("%v: field %d is hidden\n%s", size, m.focus, out)
			}
		}
	}
}

func TestTUIFitsTerminal(t *testing.T) {
	s, m := fixture(t, "客户订单明细表"+strings.Repeat("长", 40))
	check := func() {
		t.Helper()
		for _, size := range [][2]int{{120, 40}, {80, 24}, {72, 12}, {71, 24}, {30, 9}, {1, 1}} {
			m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			lines := strings.Split(m.View().Content, "\n")
			if len(lines) > size[1] {
				t.Fatalf("%v: %d rows", size, len(lines))
			}
			for _, l := range lines {
				if ansi.StringWidth(l) > size[0] {
					t.Fatalf("%v: %q", size, l)
				}
			}
		}
	}
	s.reply(Blocked, "PLAN_APPROVAL_REQUIRED", "plan")
	enter(t, m)
	for tab := range tabCount {
		letter(t, m, rune('1'+tab))
		letter(t, m, 'G')
		check()
	}
	enter(t, m)
	check()
	m.setup = true
	check()
}
