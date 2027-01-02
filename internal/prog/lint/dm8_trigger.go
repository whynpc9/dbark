package lint

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/prog/inventory"
)

func (p *parser) trigger() bool { return p.in.Context.Target.Kind == inventory.Trigger }

type triggerScope struct {
	row, when bool
	columns   []string
}

// triggerBody parses exactly the events and host from the plan. Either
// implementation granularity may be correct for a statement-level source.
// Comparing real multi-row effects is therefore mandatory after compile.
func (p *parser) triggerBody() {
	c := p.in.Context
	tr := c.Source.Trigger
	if tr == nil || tr.Disabled || tr.NotForReplication || len(tr.Order) > 0 || tr.TableID == "" || len(tr.Events) == 0 || c.Target.Returns != nil || len(c.Target.Parameters) > 0 {
		p.fail(p.peek(), "trigger_binding", "an enabled DML trigger with a planned host is required")
	}
	at := p.peek()
	timing, kind := "after", "table"
	if p.accept("INSTEAD") {
		p.expect("OF")
		timing, kind = "instead_of", "view"
	} else if !p.accept("AFTER") {
		p.fail(at, "trigger_timing", "use the timing of the source trigger")
	}
	if timing != tr.Timing {
		p.fail(at, "trigger_timing", "use the timing of the source trigger")
	}
	var events []string
	for {
		t := p.next()
		if !t.is("INSERT", "UPDATE", "DELETE") || p.peek().is("OF") {
			p.fail(t, "trigger_events", "use whole DML events")
		}
		events = append(events, strings.ToLower(t.key))
		if !p.accept("OR") {
			break
		}
	}
	slices.Sort(events)
	if !slices.Equal(events, tr.Events) {
		p.fail(at, "trigger_events", "match every source event exactly once")
	}
	p.expect("ON")
	host := p.name()
	if p.peek().is(".") {
		p.fail(host, "qualified_reference", "write the host without a schema")
	}
	for _, r := range c.Relations {
		if r.StableID == tr.TableID && r.Kind == kind && p.exact(r.Name) == p.fold(host) && slices.Contains(r.Uses, "trigger_on") {
			for _, col := range r.Columns {
				p.transitions.columns = append(p.transitions.columns, p.exact(col.Name))
			}
		}
	}
	if len(p.transitions.columns) == 0 {
		p.fail(host, "trigger_host", "use the relation bound to this trigger")
	}
	if p.accept("FOR") {
		p.expect("EACH")
		if p.accept("ROW") {
			p.transitions.row = true
		} else {
			p.expect("STATEMENT")
		}
	}
	if !p.transitions.row && timing == "instead_of" {
		p.fail(host, "trigger_level", "INSTEAD OF requires a view and FOR EACH ROW")
	}
	if p.accept("WHEN") {
		if !p.transitions.row {
			p.fail(host, "trigger_level", "WHEN requires a row trigger")
		}
		p.transitions.when = true
		p.expect("(")
		p.condition()
		p.expect(")")
		p.transitions.when = false
	}
	if p.accept("DECLARE") {
		p.declarations()
	}
	p.body(p.expect("BEGIN"))
}

// NEW and OLD are fields of the host row, never query aliases or assignment
// targets. The WHEN predicate uses NEW.x, while a DMSQL body uses :NEW.x.
func (p *parser) transition() {
	t := p.peek()
	if !p.transitions.row || p.accept(":") == p.transitions.when {
		p.fail(t, "trigger_transition", "a row trigger uses :NEW or :OLD in its body, NEW or OLD in WHEN")
	}
	ref := p.next()
	if !ref.is("NEW", "OLD") {
		p.fail(ref, "trigger_transition", "use NEW or OLD")
	}
	events := p.in.Context.Source.Trigger.Events
	if len(events) == 1 && (events[0] == "insert" && ref.is("OLD") || events[0] == "delete" && ref.is("NEW")) {
		p.fail(ref, "trigger_transition", "the event has no such transition row")
	}
	p.expect(".")
	col := p.name()
	if !slices.Contains(p.transitions.columns, p.fold(col)) {
		p.fail(col, "unknown_column", "use a column of the triggering relation")
	}
}
