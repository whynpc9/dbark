package cli

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/whynpc9/dbark/internal/plan"
)

// Basic colors follow the terminal theme. Marks and words carry the same
// meaning without color.
var (
	bold   = lipgloss.NewStyle().Bold(true)
	faint  = lipgloss.NewStyle().Faint(true)
	accent = lipgloss.NewStyle().Foreground(lipgloss.Cyan)
	good   = lipgloss.NewStyle().Foreground(lipgloss.Green)
	warn   = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
	bad    = lipgloss.NewStyle().Foreground(lipgloss.Red)
)

// Object names, DDL literals and paths come from outside. Escape anything
// that could move the cursor, or reorder or hide text under review.
func clean(s string) string {
	s = strings.ReplaceAll(s, "\t", "    ")
	if !strings.ContainsFunc(s, hidden) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if hidden(r) {
			fmt.Fprintf(&b, "<U+%04X>", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hidden(r rune) bool {
	return r == unicode.ReplacementChar || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

// textField is a single line editor. Input is always shown in full, because
// neither paths nor digests are secret.
type textField struct {
	text []rune
	pos  int
}

func (f *textField) set(s string) {
	f.text, f.pos = nil, 0
	f.insert(s)
}

func (f *textField) trimmed() string { return strings.TrimSpace(string(f.text)) }

func (f *textField) insert(s string) {
	for _, r := range s {
		if !unicode.IsControl(r) && len(f.text) < 4096 {
			f.text = slices.Insert(f.text, f.pos, r)
			f.pos++
		}
	}
}

func (f *textField) key(msg tea.KeyPressMsg) {
	switch msg.String() {
	case "left":
		f.pos = max(0, f.pos-1)
	case "right":
		f.pos = min(len(f.text), f.pos+1)
	case "home", "ctrl+a":
		f.pos = 0
	case "end", "ctrl+e":
		f.pos = len(f.text)
	case "backspace":
		if f.pos > 0 {
			f.pos--
			f.text = slices.Delete(f.text, f.pos, f.pos+1)
		}
	case "delete":
		if f.pos < len(f.text) {
			f.text = slices.Delete(f.text, f.pos, f.pos+1)
		}
	case "ctrl+u":
		f.text, f.pos = slices.Delete(f.text, 0, f.pos), 0
	default:
		f.insert(msg.Text)
	}
}

func (f *textField) view(width int, focused bool) string {
	before, after := clean(string(f.text[:f.pos])), string(f.text[f.pos:])
	if !focused {
		return ansi.Truncate(before+clean(after), width, "…")
	}
	cursor := " "
	if after != "" {
		r := []rune(after)
		cursor, after = clean(string(r[:1])), clean(string(r[1:]))
	}
	// Keep the cursor visible in a value wider than the field.
	if extra := ansi.StringWidth(before+cursor) - width; extra > 0 {
		before = ansi.TruncateLeft(before, extra+1, "…")
	}
	return ansi.Truncate(before+lipgloss.NewStyle().Reverse(true).Render(cursor)+after, width, "")
}

const sidebar = 20

func (m *ui) bodyWidth() int {
	if m.width >= 72 {
		return m.width - sidebar - 3
	}
	return max(1, m.width)
}

// Two header rows, tabs, a rule, then a rule and two footer rows. A prompt
// adds its answer to the footer.
func (m *ui) bodyHeight() int {
	if m.prompt != noPrompt {
		return max(1, m.height-8)
	}
	return max(1, m.height-7)
}

// rebuild wraps the current tab once per update. Long DDL is only measured
// again when the content or the width changes.
func (m *ui) rebuild() {
	width := m.bodyWidth()
	var lines []string
	switch {
	case m.setup:
		lines = m.setupLines(max(1, m.width))
		width = max(1, m.width)
	case m.prompt != noPrompt:
		lines = m.promptLines()
	case m.tab == tabObjects:
		lines = m.cached(tabObjects, width, m.objectLines)
	case m.tab == tabDDL:
		lines = m.cached(tabDDL, width, m.ddlLines)
	case m.tab == tabResult:
		lines = m.resultLines()
	case m.tab == tabLog:
		lines = m.logLines()
	default:
		lines = m.summaryLines()
	}
	switch {
	case m.prompt != noPrompt, m.setup, m.tab == tabSummary:
		m.body = wrap(lines, width, func(s string, n int) string { return ansi.Wrap(s, n, "") })
	case m.tab == tabObjects, m.tab == tabDDL:
		m.body = lines
	default:
		m.body = wrap(lines, width, exact)
	}
	if m.setup {
		// Arrow keys move between fields, so the focused one sets the position.
		above := wrap(lines[:setupFields+m.focus+1], width, func(s string, n int) string { return ansi.Wrap(s, n, "") })
		m.offset = len(above) - m.bodyHeight()
	}
	m.offset = max(0, min(m.offset, len(m.body)-m.bodyHeight()))
}

type wrapped struct {
	plan  *plan.Plan
	width int
	lines []string
}

func (m *ui) cached(tab, width int, render func() []string) []string {
	c := &m.wrapped[tab]
	if c.lines == nil || c.plan != m.plan || c.width != width {
		*c = wrapped{m.plan, width, wrap(render(), width, exact)}
	}
	return c.lines
}

// exact keeps every space of SQL and JSON where a line is split.
func exact(s string, width int) string { return ansi.Hardwrap(s, width, true) }

func wrap(lines []string, width int, split func(string, int) string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if ansi.StringWidth(line) <= width {
			out = append(out, line)
			continue
		}
		out = append(out, strings.Split(split(line, width), "\n")...)
	}
	return out
}

// setupFields is the number of lines above the first field.
const setupFields = 3

func (m *ui) setupLines(width int) []string {
	lines := []string{"", bold.Render("Open a migration work directory"), ""}
	for i, label := range []string{"Configuration", "Work directory", "Freeze evidence", "Package (optional)"} {
		mark := "  "
		if i == m.focus {
			mark = accent.Render("> ")
		}
		lines = append(lines, mark+fmt.Sprintf("%-20s", label)+m.fields[i].view(max(1, width-23), i == m.focus))
	}
	return append(lines, "", faint.Render("Use a new private directory for a new plan. Reuse one to continue where it stopped."))
}

func (m *ui) promptLines() []string {
	switch m.prompt {
	case promptPlan:
		return []string{bold.Render("Approve this plan and start capture"), "",
			"plan_hash  " + m.plan.PlanHash, "",
			"Capture reads the source and seals its data version. Business writes must already be stopped, transactions drained and the schema frozen.", "",
			"Type at least the first 8 digits, or paste the digest received from the approver."}
	case promptCapture:
		return []string{bold.Render("Approve this capture"), "",
			"capture_hash  " + m.header.CaptureHash, "",
			"Nothing is written to the target until the next confirmation.", "",
			"Type at least the first 8 digits, or paste the digest received from the approver."}
	case promptWrite:
		return []string{bold.Render("Write to the target and verify"), "",
			"target  " + clean(m.plan.Target.Kind) + "  " + bold.Render(clean(m.plan.Target.Namespace)), "",
			"This creates control tables, business tables and data. The namespace must be empty and used only by this run. Keep the source frozen until verification ends.", "",
			"Type the target namespace to continue."}
	case promptResume:
		return []string{bold.Render("Resume writing to the target"), "",
			"Confirm that the previous controller has stopped, the source evidence is still valid and the target is still used only by this run. Unresolved chunks are reconciled first.", "",
			"Type resume to continue."}
	}
	return nil
}

func (m *ui) summaryLines() []string {
	lines := []string{""}
	if m.job != nil {
		s := m.job.control.Snapshot()
		title := "Running " + m.job.name
		if m.job.name == "migrate" && s.Stage != "" {
			title = "Running " + s.Stage
		}
		lines = append(lines, accent.Render(title)+"  "+time.Since(m.job.started).Round(time.Second).String(), "",
			fmt.Sprintf("read rows       %d", s.Read),
			fmt.Sprintf("committed rows  %d", s.Confirmed),
			fmt.Sprintf("verified rows   %d", s.Verified), "",
			faint.Render("Read rows include retries. Totals are not estimated."), "")
		return append(lines, m.tail(min(m.recent, 6))...)
	}
	lines = append(lines, m.situation()...)
	lines = append(lines, "")
	if m.ran != "" && m.code != OK && m.state == failed {
		lines = append(lines, m.tail(min(m.recent, 6))...)
		lines = append(lines, "")
	}
	// The capture is under review, or newer than the plan, when it exists.
	if h := m.header; h != nil {
		lines = append(lines, bold.Render("Capture"), "capture_hash  "+h.CaptureHash,
			"sealed at     "+h.CreatedAt.Format(time.RFC3339),
			"evidence      "+clean(h.Level), "source        "+clean(h.SourceIdentity))
		if h.PackageHash != "" {
			lines = append(lines, "package_hash  "+h.PackageHash)
		}
		lines = append(lines, "")
	}
	if p := m.plan; p != nil {
		lines = append(lines, m.planLines(*p)...)
	}
	return lines
}

// situation explains where the workflow stands and what may happen next.
func (m *ui) situation() []string {
	status := clean(m.last.Status)
	switch {
	case m.ran == "" && m.state == waiting:
		return []string{warn.Render("This directory already holds a run."), "Check its status on the target before resuming or verifying."}
	case m.ran == "":
		return []string{bold.Render("Ready to inspect the source."),
			"This reads the source catalog and writes an inventory and a plan into the work directory. Nothing is written to the target."}
	case m.code == Interrupted:
		return []string{warn.Render("Interrupted."), "Keep all artifacts. If the target was being written, check status before resuming."}
	case m.code == Unknown || m.last.Status == "RECOVERY_REQUIRED" || len(m.last.UnknownChunks) > 0:
		return []string{bad.Render("RECOVERY_REQUIRED. A target outcome is unknown."),
			"Do not resend data or start another run. Confirm that the old controller has stopped, then resume this run."}
	case m.code == VerifyFailed:
		return []string{bad.Render("Verification found differences."),
			"Do not cut over. Inspect " + clean(filepath.Join(m.in.runDir(), "verify.json")) + "."}
	case m.code == OK && m.last.Status == "READY_FOR_CUTOVER" && m.last.ReadyForCutover:
		return []string{good.Render("READY_FOR_CUTOVER. The approved scope passed verification."),
			"This tool does not switch the application. Complete the remaining manual checks before granting business writes."}
	case m.code == OK && m.last.Status == "SAMPLED":
		return []string{warn.Render("SAMPLED. The rehearsal passed, but this is not ready for cutover.")}
	case m.last.Status == "PLAN_APPROVAL_REQUIRED" && m.state == waiting:
		return []string{warn.Render("Plan approval required."), "Review the Objects and DDL tabs, then press enter."}
	case m.step == stepConfirm && m.state == waiting:
		return []string{warn.Render("Both digests are approved. Target writes are not confirmed."), "Press enter to confirm the target."}
	case m.last.Status == "CAPTURE_APPROVAL_REQUIRED" && m.state == waiting:
		return []string{warn.Render("Capture approval required."), "Review the capture below, then press enter."}
	case m.step == stepPlan && m.plan != nil && !m.plan.Executable:
		return []string{bad.Render("The plan is blocked."),
			"See the Objects tab for reasons and approval hashes. Update the configuration, then plan in a new work directory."}
	case m.code == Unsafe:
		next := "Keep all artifacts and check the run's status."
		if m.ran == "migrate" {
			next = "Approvals given in this session were discarded."
		}
		return []string{bad.Render("Stopped. An artifact, identity or approval does not match."), next}
	case m.code != OK:
		line := fmt.Sprintf("%s stopped with exit code %d.", m.ran, m.code)
		if status != "" {
			line = status + ". " + line
		}
		return []string{bad.Render(line)}
	case m.last.Status == "WRITES_OPEN":
		return []string{good.Render("WRITES_OPEN. The target was handed over."), "This run can no longer be resumed or verified."}
	case m.last.Status == "DATA_LOADED":
		return []string{warn.Render("DATA_LOADED. The target has not been verified yet."), "Press v to verify both sides independently."}
	case m.step == stepLoad:
		return []string{warn.Render(status + ". The load is not finished."),
			fmt.Sprintf("The target confirms %d rows in %d chunks.", m.last.Target.LoadedRows, m.last.Target.CompletedChunks),
			"If no controller is still running, press r to resume."}
	default:
		return []string{bold.Render(status), "The Result tab shows the full response. Press v to verify again."}
	}
}

func (m *ui) planLines(p plan.Plan) []string {
	counts := map[plan.Decision]int{}
	for _, o := range p.Objects {
		counts[o.Decision]++
	}
	lines := []string{bold.Render("Plan"), "plan_hash     " + p.PlanHash,
		"source        " + clean(p.Source.Kind+"  "+p.Source.Database+"  "+strings.Join(p.Source.Schemas, ", ")),
		"target        " + clean(p.Target.Kind+"  "+p.Target.Namespace),
		"verification  " + clean(p.Verification.Level), "consistency   " + clean(p.Policy.Consistency)}
	total := fmt.Sprintf("objects       %d", len(p.Objects))
	for _, d := range []plan.Decision{plan.Auto, plan.OverrideRequired, plan.Blocked, plan.Unverified, plan.Excluded} {
		if counts[d] > 0 {
			total += fmt.Sprintf("  %s %d", d, counts[d])
		}
	}
	lines = append(lines, total)
	lines = section(lines, "Blockers", p.Blockers)
	var gaps []string
	for _, g := range p.Gaps {
		gaps = append(gaps, g.Scope+": "+g.Reason)
	}
	lines = section(lines, "Permission gaps", gaps)
	lines = section(lines, "Unverified target capabilities", p.Target.Missing)
	lines = section(lines, "Unsupported target capabilities", p.Target.Unsupported)
	return section(lines, "Preconditions", p.Preconditions)
}

func section(lines []string, title string, items []string) []string {
	if len(items) == 0 {
		return lines
	}
	lines = append(lines, "", bold.Render(title))
	for _, it := range items {
		lines = append(lines, "- "+clean(it))
	}
	return lines
}

// objectLines lists everything that needs a decision first.
func (m *ui) objectLines() []string {
	if m.plan == nil {
		return []string{"", faint.Render("No plan yet.")}
	}
	rank := func(o plan.Entry) int {
		return slices.Index([]plan.Decision{plan.Blocked, plan.OverrideRequired, plan.Unverified, plan.Excluded, plan.Auto}, o.Decision)
	}
	objects := slices.Clone(m.plan.Objects)
	slices.SortStableFunc(objects, func(a, b plan.Entry) int { return rank(a) - rank(b) })
	var lines []string
	for _, o := range objects {
		style := good
		switch o.Decision {
		case plan.Blocked:
			style = bad
		case plan.OverrideRequired, plan.Unverified:
			style = warn
		case plan.Excluded:
			style = faint
		}
		title := style.Render(string(o.Decision)) + "  " + clean(o.Kind) + "  " + bold.Render(clean(o.QualifiedName))
		if o.TargetName != "" {
			title += " -> " + clean(o.TargetName)
		}
		lines = append(lines, title)
		add := func(format string, args ...any) { lines = append(lines, "    "+clean(fmt.Sprintf(format, args...))) }
		for _, r := range o.Reasons {
			add("%s", r)
		}
		if e := o.Exclusion; e != nil {
			add("excluded: %s%s", e.Reason, approval(e.Approval))
		}
		for _, t := range o.Mappings {
			name := fmt.Sprintf("column %d", t.Column)
			for _, c := range o.Columns {
				if c.Ordinal == t.Column {
					name = c.Name
				}
			}
			line := name + "  " + t.Source + " -> " + t.Target
			if t.Decision != plan.Auto {
				line += "  " + string(t.Decision)
			}
			if len(t.Behavior) > 0 {
				line += "  changes: " + strings.Join(t.Behavior, ", ")
			}
			if t.Transform != nil {
				line += "  lossy transformation"
			}
			add("%s", line)
		}
		if o.TypeApprovalHash != "" {
			add("type_approval_hash %s", o.TypeApprovalHash)
		}
		for _, c := range o.Changes {
			add("%s: %s%s", c.Action, c.Impact, approval(c.Approval))
		}
		if v := o.Conversion; v != nil && v.Failure != nil {
			add("view line %d: %s, %s", v.Failure.Line, v.Failure.Construct, v.Failure.Reason)
		}
		if d := o.Direct; d != nil {
			add("direct transfer, interruption: %s", d.OnInterruption)
		}
		if o.Spool {
			add("encrypted table spool")
		}
	}
	return lines
}

func approval(a plan.Approval) string {
	if a.Approved {
		return "  [approved " + a.Ref + "]"
	}
	return "  [needs approval " + a.Hash + "]"
}

func (m *ui) ddlLines() []string {
	if m.plan == nil {
		return []string{"", faint.Render("No DDL yet.")}
	}
	lines := strings.Split(strings.TrimSuffix(m.ddl, "\n"), "\n")
	for i := range lines {
		lines[i] = clean(lines[i])
	}
	return lines
}

func (m *ui) resultLines() []string {
	if m.output == "" {
		return []string{"", faint.Render("No result yet.")}
	}
	lines := strings.Split(m.output, "\n")
	for i := range lines {
		lines[i] = clean(lines[i])
	}
	return lines
}

func (m *ui) logLines() []string {
	if len(m.log) == 0 {
		return []string{"", faint.Render("Nothing has run yet.")}
	}
	return m.tail(len(m.log))
}

func (m *ui) tail(n int) []string {
	var lines []string
	for _, l := range m.log[max(0, len(m.log)-n):] {
		lines = append(lines, faint.Render(clean(l)))
	}
	return lines
}

func (m *ui) steps() []string {
	lines := make([]string, 0, stepEnd)
	for i, name := range []string{"Inspect", "Plan", "Approve plan", "Capture", "Approve capture", "Confirm target", "Load", "Verify"} {
		switch {
		case i < m.step:
			lines = append(lines, good.Render("✓")+" "+name)
		case i > m.step || m.state == pending:
			lines = append(lines, faint.Render("· "+name))
		case m.state == running:
			lines = append(lines, accent.Render("▸ ")+bold.Render(name))
		case m.state == waiting:
			lines = append(lines, warn.Render("? ")+bold.Render(name))
		default:
			lines = append(lines, bad.Render("✗ ")+bold.Render(name))
		}
	}
	return lines
}

func (m *ui) help() string {
	switch {
	case m.setup:
		return "enter open  tab next field  esc quit"
	case m.prompt != noPrompt:
		return "enter confirm  esc cancel  up/down scroll"
	case m.job != nil:
		return "ctrl+c stop  tab switch view  up/down scroll"
	case m.hasRun():
		return "s status  r resume  v verify  tab switch view  up/down scroll  q quit"
	}
	return "enter " + m.nextAction() + "  tab switch view  up/down scroll  q quit"
}

func (m *ui) nextAction() string {
	switch {
	case m.state == waiting && m.step == stepApprovePlan:
		return "approve plan"
	case m.state == waiting && m.step == stepApproveCapture:
		return "approve capture"
	case m.planHash != "" && m.captureHash != "":
		return "confirm target"
	case m.ran == "":
		return "start"
	}
	return "retry"
}

func (m *ui) View() tea.View {
	v := tea.NewView("")
	if m.quitting {
		return v
	}
	v.AltScreen = true
	fit := func(s string) string { return ansi.Truncate(s, max(1, m.width), "…") }
	rule := faint.Render(strings.Repeat("─", max(1, m.width)))

	head, second := bold.Render("dbark"), faint.Render("offline database migration")
	if !m.setup {
		head += "  " + clean(m.cfg.Source.Kind+" -> "+m.cfg.Target.Kind+"  "+m.cfg.Target.Namespace)
		second = faint.Render(clean(m.in.work))
	}
	rows := []string{fit(head), fit(second)}
	tabs := ""
	if !m.setup {
		for i, name := range []string{"Summary", "Objects", "DDL", "Result", "Log"} {
			label := fmt.Sprintf(" %d %s ", i+1, name)
			if i == m.tab {
				label = lipgloss.NewStyle().Reverse(true).Render(label)
			}
			tabs += label
		}
	}
	rows = append(rows, fit(tabs), rule)

	height := m.bodyHeight()
	body := m.body[m.offset:min(len(m.body), m.offset+height)]
	var side []string
	if !m.setup && m.width >= 72 {
		side = m.steps()
	}
	for i := range height {
		line := ""
		if i < len(body) {
			line = body[i]
		}
		if side != nil {
			left := ""
			if i < len(side) {
				left = side[i]
			}
			line = left + strings.Repeat(" ", max(0, sidebar-ansi.StringWidth(left))) + faint.Render("│") + " " + line
		}
		rows = append(rows, fit(line))
	}

	position := ""
	if len(m.body) > height {
		position = fmt.Sprintf("  lines %d-%d of %d", m.offset+1, m.offset+len(body), len(m.body))
	}
	rows = append(rows, rule)
	if m.prompt != noPrompt {
		rows = append(rows, fit(accent.Render("> ")+m.answer.view(max(1, m.width-3), true)))
	}
	rows = append(rows, fit(warn.Render(clean(m.notice))), fit(faint.Render(m.help()+position)))
	if extra := len(rows) - max(1, m.height); extra > 0 {
		// The answer matters more than the header when a prompt is open.
		if m.prompt != noPrompt {
			rows = rows[extra:]
		} else {
			rows = rows[:len(rows)-extra]
		}
	}
	v.SetContent(strings.Join(rows, "\n"))
	return v
}
