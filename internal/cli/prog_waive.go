package cli

import (
	"bufio"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
)

// progWaive accepts one thing that the cases cannot show: a branch without a
// case, or a value that no run repeats. Like prog exclude it needs a person
// at a terminal, and no flag confirms.
func progWaive(c *progCall) int {
	reason := c.flags.String("reason", "", "why this is acceptable")
	branch := c.flags.String("branch", "", "branch id without a case")
	name := c.flags.String("nondeterministic", "", "case that declares nondeterministic")
	if !c.parse(1, 1) || !plainText(*reason) || (*branch == "") == (*name == "") {
		return c.misuse()
	}
	prompt, ok := c.stderr.(*os.File)
	if !ok || c.stdin == nil || !term.IsTerminal(prompt.Fd()) || !term.IsTerminal(c.stdin.Fd()) {
		fmt.Fprintln(c.stderr, "prog waive requires an interactive terminal. It cannot be confirmed by a script")
		return Usage
	}
	// The decision is the operator's. An agent may hold the object meanwhile.
	c.passive = true
	s, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer func() { s.Close() }()
	shown, what, code := c.waiver(s, *branch, *name)
	if code != OK {
		return code
	}
	// Nobody has to wait for the answer. It counts for the texts as shown.
	full := s.space.QualifiedName
	s.Close()
	c.locks.Release(locks.Root)
	fmt.Fprintf(prompt, "Accept for %s that %s\nThis holds for the current source and target text only.\nReason: %s\nType the full name to confirm: ", full, what, *reason)
	line, err := bufio.NewReader(c.stdin).ReadString('\n')
	if err != nil || strings.TrimRight(line, "\r\n") != full {
		fmt.Fprintln(prompt, "not confirmed, nothing changed")
		return Usage
	}
	again, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	s = again
	w, _, code := c.waiver(s, *branch, *name)
	if code != OK {
		return code
	}
	if w != shown || s.space.QualifiedName != full {
		fmt.Fprintln(c.stderr, "the object changed while you were asked. Nothing was accepted")
		return Unsafe
	}
	w.Reason, w.At = *reason, time.Now().UTC().Truncate(time.Second)
	old, err := s.space.Waivers()
	if err != nil {
		return c.fail(err, Unsafe)
	}
	file, err := difftest.DecodeWaivers(old, s.space.StableID)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	data, err := file.Add(w)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if err := s.space.Waive(data); err != nil {
		return c.fail(err, Unsafe)
	}
	if err := s.gather(); err != nil {
		return c.fail(err, Unsafe)
	}
	return c.emit(struct {
		stateResult
		Waiver difftest.Waiver `json:"waiver"`
	}{s.state("prog_waived"), w}, "recorded. Run prog test again", OK)
}

// waiver binds the decision to the current texts and says in words what the
// person accepts. Any code but OK has been explained already.
func (c *progCall) waiver(s *subject, branch, name string) (w difftest.Waiver, what string, code int) {
	if code, stop := c.unsupported(s); stop {
		return w, "", code
	}
	if s.target == nil {
		fmt.Fprintln(c.stderr, "there is no target.sql yet. A waiver belongs to one exact translation")
		return w, "", Blocked
	}
	contract, err := s.contract()
	if err != nil {
		return w, "", c.fail(err, Unsafe)
	}
	w = difftest.Waiver{SourceSHA256: contract.Outline.SourceSHA256, TargetSHA256: contract.TargetSHA256}
	if branch != "" {
		b, ok := contract.Outline.Branch(branch)
		if !ok || contract.Outline.Status != outline.Complete {
			fmt.Fprintln(c.stderr, "the outline has no such branch, or it is partial")
			return w, "", Blocked
		}
		w.Kind, w.Branch, w.BranchIDVersion = difftest.WaiveBranch, b.ID, outline.BranchIDVersion
		return w, fmt.Sprintf("no case covers branch %s (%s %s, source.sql:%d:%d)", b.ID, b.Kind, b.Role, b.At.Line, b.At.Column), OK
	}
	if s.registry == nil {
		return w, "", c.fail(sandbox.ErrNotAdmitted, Blocked)
	}
	// Fixtures need the tables of the called routines too.
	t, err := c.trial(s, s.registry.Identity.Namespace, true)
	if err != nil {
		return w, "", c.fail(err, Blocked)
	}
	suite, _, err := s.suite(t.contract)
	if err != nil {
		return w, "", c.fail(err, Unsafe)
	}
	i := slices.IndexFunc(suite.Cases, func(k difftest.Case) bool { return k.Name == name && k.Masked[difftest.Return] != "" })
	if i < 0 || len(suite.Findings) > 0 {
		fmt.Fprintln(c.stderr, "no valid case of this name declares nondeterministic")
		return w, "", Blocked
	}
	k := suite.Cases[i]
	w.Kind, w.Case, w.CaseSHA256 = difftest.WaiveNondeterministic, k.Name, k.Hash
	return w, fmt.Sprintf("the returned value of case %s is not compared. Stated reason: %s", k.Name, k.Masked[difftest.Return]), OK
}
