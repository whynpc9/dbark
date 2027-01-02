package lint

import (
	"slices"

	"github.com/whynpc9/dbark/internal/prog/inventory"
)

func (p *parser) procedure() bool { return p.in.Context.Target.Kind == inventory.Procedure }

// write binds the destination independently of query aliases, local names
// and CTEs. A table that the source only reads is never a write destination.
func (p *parser) write() {
	verb := p.next()
	if verb.is("INSERT") {
		p.expect("INTO")
	} else if verb.is("DELETE") {
		p.expect("FROM")
	}
	name := p.name()
	if p.peek().is(".") {
		p.fail(name, "qualified_reference", "write the planned table name without a schema")
	}
	columns, ok := p.relation(name)
	if !ok {
		p.fail(name, "unknown_relation", "only planned tables can be written")
	}
	for _, r := range p.in.Context.Relations {
		if p.fold(name) == p.exact(r.Name) && !slices.Contains(r.Uses, "write") {
			p.fail(name, "read_only_relation", "the source does not write this table")
		}
	}
	written := map[string]bool{}
	column := func() {
		col := p.name()
		key := p.fold(col)
		if !contains(columns, key) {
			p.report(col, "unknown_column", "")
		} else if written[key] {
			p.report(col, "duplicate_name", "")
		}
		written[key] = true
	}
	if verb.is("INSERT") {
		p.expect("(")
		for {
			column()
			if !p.accept(",") {
				break
			}
		}
		p.expect(")")
		if p.peek().is("SELECT", "WITH") {
			fields := p.topQuery(false)
			if len(fields) != len(written) {
				p.report(verb, "column_count", "")
			}
		} else {
			p.expect("VALUES")
			for {
				if p.arguments() != len(written) {
					p.report(verb, "column_count", "")
				}
				if !p.accept(",") {
					break
				}
			}
		}
	} else {
		p.query = &query{sources: []source{{name: p.fold(name), columns: columns}}}
		if verb.is("UPDATE") {
			p.expect("SET")
			for {
				column()
				p.expect("=")
				p.expression()
				if !p.accept(",") {
					break
				}
			}
		}
		if p.accept("WHERE") {
			p.expression()
		}
		p.query = nil
	}
	p.settle()
	p.expect(";")
}
