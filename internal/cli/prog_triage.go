package cli

import (
	"fmt"
	"strings"

	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/triage"
)

func progTriage(c *progCall) int {
	if !c.parse(0, 0) {
		return c.misuse()
	}
	root, err := c.openRoot(locks.Exclusive)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	if err := root.Triaged(); err != nil {
		return c.fail(err, Unsafe)
	}
	return c.emit(root.Triage, triageText(*root.Triage), OK)
}

func triageText(t triage.Triage) string {
	var b strings.Builder
	names := map[string]string{}
	for _, i := range t.Items {
		names[i.StableID] = i.QualifiedName
	}
	for _, i := range t.Items {
		fmt.Fprintf(&b, "%-14s %s", i.Verdict, i.QualifiedName)
		if len(i.Reasons) > 0 {
			fmt.Fprintf(&b, "  %s", strings.Join(i.Reasons, ", "))
		}
		b.WriteByte('\n')
		if len(i.Needs) > 0 {
			fmt.Fprintf(&b, "%-14s wave %d, after", "", i.Order)
			for _, id := range i.Needs {
				fmt.Fprintf(&b, " %s", names[id])
			}
			b.WriteByte('\n')
		}
		for _, d := range i.Disagreements {
			fmt.Fprintf(&b, "%-14s %s is only in the %s\n", "", d.Name, d.OnlyIn)
		}
	}
	if !t.Complete {
		b.WriteString("the inventory is incomplete\n")
	}
	if b.Len() == 0 {
		return "no program objects"
	}
	return b.String()
}
