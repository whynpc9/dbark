package lint

import "strconv"

// query is one SELECT level. Columns resolve inside out.
type query struct {
	outer   *query
	sources []source
	outputs []string // folded names of the select list, empty if unnamed
	ctes    map[string][]string
}

type source struct {
	name    string   // alias or table name, folded
	columns []string // nil if unknown
}

// pending is a name that could be resolved only after its FROM clause.
type pending struct {
	path  []token
	query *query
	order bool
}

// topQuery parses a query that starts in procedural code. With into, it must
// store its single row in variables: a bare SELECT would return a result set.
func (p *parser) topQuery(into bool) []string {
	start := p.peek()
	outer := p.query
	p.query = nil
	fields, stored := p.fullQuery(into)
	if into && !stored && !p.procedure() {
		p.report(start, "result_set_in_function", "use SELECT ... INTO")
	}
	p.settle()
	p.query = outer
	return fields
}

// fullQuery is a query expression with WITH, set operations and ORDER BY.
func (p *parser) fullQuery(into bool) ([]string, bool) {
	defer p.deeper(p.peek())()
	holder := &query{outer: p.query, ctes: map[string][]string{}}
	p.query = holder
	defer func() { p.query = holder.outer }()
	if p.accept("WITH") {
		for {
			name := p.name()
			if t := p.peek(); !t.is("AS") {
				p.fail(t, "unsupported_query", "name the columns inside the CTE")
			}
			p.next()
			p.expect("(")
			fields, _ := p.fullQuery(false)
			p.expect(")")
			if _, ok := holder.ctes[p.fold(name)]; ok {
				p.report(name, "duplicate_name", "")
			}
			holder.ctes[p.fold(name)] = fields
			if !p.accept(",") {
				break
			}
		}
	}
	fields, first, stored := p.selectCore(into)
	for p.peek().is("UNION", "INTERSECT", "EXCEPT", "MINUS") {
		t := p.next()
		p.accept("ALL")
		more, _, _ := p.selectCore(false)
		if len(more) != len(fields) {
			p.report(t, "column_count", "")
		}
		first = &query{outer: holder, outputs: fields} // only output names remain visible
	}
	if p.accept("ORDER") {
		p.expect("BY")
		p.query = first
		p.orderList(true)
		p.query = holder
	}
	if p.accept("LIMIT") {
		p.expression()
		if p.accept("OFFSET", ",") {
			p.expression()
		}
	} else if p.accept("FETCH") {
		if !p.accept("FIRST", "NEXT") {
			p.fail(p.peek(), "syntax", "expected FIRST")
		}
		p.expression()
		if !p.accept("ROW", "ROWS") {
			p.fail(p.peek(), "syntax", "expected ROWS")
		}
		p.expect("ONLY")
	}
	if t := p.peek(); t.is("FOR") {
		p.fail(t, "unsupported_query", "a function must not lock rows")
	}
	return fields, stored
}

func (p *parser) orderList(outputs bool) {
	for {
		mark := len(p.pend)
		p.expression()
		for i := mark; i < len(p.pend) && outputs; i++ {
			p.pend[i].order = p.pend[i].query == p.query
		}
		p.accept("ASC", "DESC")
		if p.accept("NULLS") && !p.accept("FIRST", "LAST") {
			p.fail(p.peek(), "syntax", "expected FIRST or LAST")
		}
		if !p.accept(",") {
			return
		}
	}
}

func (p *parser) selectCore(into bool) ([]string, *query, bool) {
	p.expect("SELECT")
	q := &query{outer: p.query}
	p.query = q
	defer func() { p.query = q.outer }()
	p.accept("DISTINCT", "ALL")
	if p.accept("TOP") {
		if t := p.next(); t.kind != number {
			p.fail(t, "syntax", "expected a number")
		}
		if t := p.peek(); t.is("PERCENT", "WITH", ",") {
			p.fail(t, "unsupported_query", "")
		}
	}
	for {
		t := p.peek()
		if t.is("*") || p.isName(t) && p.at(1).is(".") && p.at(2).is("*") {
			p.fail(t, "select_star", "list the columns")
		}
		start := p.i
		p.expression()
		name := "" // only a plain column names itself
		if n := p.i - start; n == 1 && p.isName(t) || n == 3 && p.isName(t) && p.at(-2).is(".") {
			name = p.fold(p.at(-1))
		}
		if p.accept("AS") || p.isName(p.peek()) {
			name = p.fold(p.name())
		}
		q.outputs = append(q.outputs, name)
		if !p.accept(",") {
			break
		}
	}
	stored := false
	if t := p.peek(); t.is("INTO") {
		if !into {
			p.fail(t, "unexpected_into", "")
		}
		p.next()
		stored = true
		n := 0
		for {
			if n += p.destination(); !p.accept(",") {
				break
			}
		}
		if n != len(q.outputs) {
			p.report(t, "into_count", "the query returns "+strconv.Itoa(len(q.outputs))+" columns")
		}
	}
	if p.accept("FROM") {
		p.from(q)
	}
	if p.accept("WHERE") {
		p.expression()
	}
	if p.accept("GROUP") {
		p.expect("BY")
		for {
			if p.expression(); !p.accept(",") {
				break
			}
		}
	}
	if p.accept("HAVING") {
		p.expression()
	}
	if t := p.peek(); t.is("CONNECT", "START", "WINDOW", "QUALIFY") {
		p.fail(t, "unsupported_query", "")
	}
	return q.outputs, q, stored
}

func (p *parser) from(q *query) {
	for {
		p.source(q)
		for {
			if p.accept("CROSS") {
				p.expect("JOIN")
				p.source(q)
				continue
			}
			joined := p.accept("INNER")
			if !joined && p.accept("LEFT", "RIGHT", "FULL") {
				joined = true
				p.accept("OUTER")
			}
			if !p.peek().is("JOIN") {
				if joined {
					p.fail(p.peek(), "syntax", "expected JOIN")
				}
				break
			}
			p.next()
			p.source(q)
			p.expect("ON")
			p.expression()
		}
		if !p.accept(",") {
			return
		}
	}
}

func (p *parser) source(q *query) {
	t := p.peek()
	var s source
	if p.accept("(") {
		// A derived table cannot see its siblings.
		outer := p.query
		p.query = q.outer
		fields, _ := p.fullQuery(false)
		p.query = outer
		p.expect(")")
		p.accept("AS")
		if !p.isName(p.peek()) {
			p.fail(p.peek(), "syntax", "a derived table needs an alias")
		}
		s = source{p.fold(p.next()), fields}
	} else {
		name := p.name()
		if n := p.peek(); n.is(".") {
			p.fail(name, "qualified_reference", "name planned tables without a schema")
		} else if n.is("(", "%") {
			p.fail(name, "unsupported_query", "a table function is not supported here")
		}
		columns, ok := p.cte(name)
		if !ok {
			columns, ok = p.relation(name)
		}
		if !ok && name.kind == word && name.key == "DUAL" {
			columns, ok = []string{}, true
		}
		if !ok {
			p.report(name, "unknown_relation", "only tables in context.json may be read")
			columns = nil
		}
		s = source{p.fold(name), columns}
		if p.accept("AS") || p.isName(p.peek()) {
			s.name = p.fold(p.name())
		}
	}
	for _, other := range q.sources {
		if other.name == s.name {
			p.report(t, "duplicate_name", "give each source its own alias")
		}
	}
	q.sources = append(q.sources, s)
}

func (p *parser) cte(name token) ([]string, bool) {
	for q := p.query; q != nil; q = q.outer {
		if fields, ok := q.ctes[p.fold(name)]; ok {
			return fields, true
		}
	}
	return nil, false
}

// relation returns the folded columns of a planned table.
func (p *parser) relation(name token) ([]string, bool) {
	for _, r := range p.in.Context.Relations {
		if p.exact(r.Name) == p.fold(name) {
			out := make([]string, len(r.Columns))
			for i, c := range r.Columns {
				out[i] = p.exact(c.Name)
			}
			return out, true
		}
	}
	return nil, false
}
