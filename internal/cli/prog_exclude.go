package cli

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/term"

	"github.com/whynpc9/dbark/internal/prog/locks"
)

// progExclude is the only way to drop an object from scope. It needs a
// person at a terminal who types the object's name. There is deliberately no
// flag that confirms, so a script or an agent cannot shrink the scope.
func progExclude(c *progCall) int {
	reason := c.flags.String("reason", "", "why the object is not migrated")
	app := c.flags.String("move-to-app", "", "where the logic goes instead")
	if !c.parse(1, 1) || !plainText(*reason) || *app != "" && !plainText(*app) {
		return c.misuse()
	}
	prompt, ok := c.stderr.(*os.File)
	if !ok || c.stdin == nil || !term.IsTerminal(prompt.Fd()) || !term.IsTerminal(c.stdin.Fd()) {
		fmt.Fprintln(c.stderr, "prog exclude requires an interactive terminal. It cannot be confirmed by a script")
		return Usage
	}
	root, err := c.openRoot(locks.Shared)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer func() { root.Close() }()
	o, err := root.Find(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if _, err := root.Verdict(o.StableID); err != nil {
		return c.fail(err, Unsafe)
	}
	before, err := o.Digest()
	if err != nil {
		return c.fail(err, Unsafe)
	}
	// Nobody has to wait for the answer. It counts for the object as shown.
	root.Close()
	c.locks.Release(locks.Root)
	fmt.Fprintf(prompt, "Exclude %s (%s) from the migration?\nIt will not exist on the target, and everything that needs it becomes blocked.\nReason: %s\n", o.QualifiedName, o.Kind, *reason)
	if *app != "" {
		fmt.Fprintf(prompt, "Moves to the application: %s\n", *app)
	}
	fmt.Fprint(prompt, "Type the full name to confirm: ")
	line, err := bufio.NewReader(c.stdin).ReadString('\n')
	if err != nil || strings.TrimRight(line, "\r\n") != o.QualifiedName {
		fmt.Fprintln(prompt, "not confirmed, nothing changed")
		return Usage
	}
	again, err := c.openRoot(locks.Exclusive)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	root = again
	now, _ := root.Inventory.Find(o.StableID)
	if digest, err := now.Digest(); err != nil || digest != before {
		fmt.Fprintln(c.stderr, "the object changed while you were asked. Nothing was excluded")
		return Unsafe
	}
	ex := root.Exclusions
	if err := ex.Add(o, *reason, *app, time.Now()); err != nil {
		return c.fail(err, Unsafe)
	}
	if err := root.Exclude(ex); err != nil {
		return c.fail(err, Unsafe)
	}
	item, err := root.Verdict(o.StableID)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	return c.emit(struct {
		Status     string `json:"status"`
		TriageHash string `json:"triage_hash"`
		Item       any    `json:"item"`
	}{"prog_excluded", root.Triage.TriageHash, item}, "excluded "+o.QualifiedName, OK)
}

func plainText(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 1000 && !strings.ContainsFunc(s, unicode.IsControl)
}
