package difftest

import (
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	OutParams  = "out_params"
	ResultSets = "result_sets"
	Tables     = "tables"
	RowCount   = "rowcount"
	Ordered    = "ordered"
	Multiset   = "multiset"
	MaxSets    = 32
)

// Procedure describes the facts needed by both adapters. A row count may
// be exported by a known OUTPUT parameter instead of the final DML.
type Procedure struct {
	Writes      bool
	LastDML     bool // unconditionally the final statement
	CountParams []string
	Marker      string // sandbox-private transaction witness
}

func (p *parser) procedure() bool { return p.contract.Procedure != nil }

func yes(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.ShortTag() == "!!bool" && n.Value == "true"
}

func (p *parser) message(k *Case, n *yaml.Node) {
	m := p.fields(n, "message")["message"]
	if m == nil || m.ShortTag() != "!!str" || !reasonText(m.Value) {
		p.fail(n, "invalid_observation", Error, "write true, or message with a text fragment")
	}
	k.Message = m.Value
}

// Every effect counts, including a table that the case left empty. Lists
// are a check on the contract, never a projection that can hide a write.
func (p *parser) observations(k *Case, n *yaml.Node) {
	fields := p.fields(n, OutParams, ResultSets, Tables, RowCount, Error)
	for name := range fields {
		k.Observe[name] = true
	}
	c := p.contract
	var outputs []string
	for _, f := range c.Parameters {
		if f.Output {
			outputs = append(outputs, f.Source)
		}
	}
	p.all(n, fields[OutParams], OutParams, len(outputs), func(s string) int {
		return slices.Index(outputs, strings.TrimPrefix(s, "@"))
	})
	p.all(n, fields[Tables], Tables, len(c.Tables), func(s string) int {
		return slices.IndexFunc(c.Tables, func(t Table) bool { return named(s, t.Schema, t.Name) })
	})
	sets := fields[ResultSets]
	if sets == nil || sets.Kind != yaml.SequenceNode || len(sets.Content) > MaxSets {
		p.fail(orNode(sets, n), "result_sets_expected", ResultSets, "list one order per result set or []")
	}
	for _, item := range sets.Content {
		order := item
		if item.Kind == yaml.MappingNode {
			order = p.fields(item, "order")["order"]
		}
		if order == nil || order.ShortTag() != "!!str" || (order.Value != Ordered && order.Value != Multiset) {
			p.fail(item, "result_set_order", ResultSets, "choose ordered or multiset")
		}
		k.Sets = append(k.Sets, order.Value)
	}
	if v := fields[Error]; v == nil {
		p.fail(n, "missing_observe", Error, "observe every error path")
	} else if !yes(v) {
		p.message(k, v)
	}
	if v := fields[RowCount]; v == nil {
		if c.Procedure.Writes {
			p.fail(n, "missing_observe", RowCount, "observe the affected rows")
		}
	} else if yes(v) {
		if !c.Procedure.LastDML {
			p.fail(v, "rowcount_not_proven", RowCount, "use a captured OUTPUT count unless the final statement is DML")
		}
	} else {
		m := p.fields(v, "out_param")["out_param"]
		if m == nil || m.ShortTag() != "!!str" || !slices.Contains(c.Procedure.CountParams, strings.TrimPrefix(m.Value, "@")) {
			p.fail(v, "rowcount_not_proven", RowCount, "use true or an OUTPUT parameter assigned from @@ROWCOUNT")
		}
		k.CountParam = strings.TrimPrefix(m.Value, "@")
	}
}

func (p *parser) all(parent, n *yaml.Node, name string, total int, index func(string) int) {
	if yes(n) || n == nil && total == 0 {
		return
	}
	if n == nil || n.Kind != yaml.SequenceNode || len(n.Content) != total {
		p.fail(orNode(n, parent), "incomplete_observation", name, "write true or list all planned names")
	}
	seen := make(map[int]bool)
	for _, v := range n.Content {
		i := index(v.Value)
		if v.ShortTag() != "!!str" || i < 0 || seen[i] {
			p.fail(v, "invalid_observation", name, "use each planned name once")
		}
		seen[i] = true
	}
}
