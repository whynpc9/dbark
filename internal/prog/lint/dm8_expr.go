package lint

import (
	"strconv"
	"strings"
)

// expression accepts values and conditions alike. The server decides whether
// the types fit, and the sandbox reports it.
func (p *parser) expression() {
	defer p.deeper(p.peek())()
	p.conjunction()
	for p.accept("OR") {
		p.conjunction()
	}
}

func (p *parser) conjunction() {
	p.negation()
	for p.accept("AND") {
		p.negation()
	}
}

func (p *parser) negation() {
	for p.accept("NOT") {
	}
	p.predicate()
}

func (p *parser) predicate() {
	if p.accept("EXISTS") {
		p.expect("(")
		p.fullQuery(false)
		p.expect(")")
		return
	}
	p.sum()
	t := p.peek()
	if p.accept("=", "<>", "!=", "<", ">", "<=", ">=") {
		if n := p.peek(); n.is("ALL", "ANY", "SOME") {
			p.fail(n, "unsupported_expression", "")
		}
		p.sum()
		if n := p.peek(); n.is("=", "<>", "!=", "<", ">", "<=", ">=") {
			p.fail(n, "syntax", "")
		}
		return
	}
	if p.accept("IS") {
		p.accept("NOT")
		p.expect("NULL")
		return
	}
	not := p.accept("NOT")
	switch {
	case p.accept("IN"):
		p.expect("(")
		if p.peek().is("SELECT", "WITH") {
			p.fullQuery(false)
		} else {
			for {
				if p.expression(); !p.accept(",") {
					break
				}
			}
		}
		p.expect(")")
	case p.accept("LIKE"):
		p.sum()
		if p.accept("ESCAPE") {
			p.sum()
		}
	case p.accept("BETWEEN"):
		p.sum()
		p.expect("AND")
		p.sum()
	case not:
		p.fail(t, "syntax", "")
	}
}

func (p *parser) sum() {
	p.product()
	for p.accept("+", "-", "||") {
		p.product()
	}
}

func (p *parser) product() {
	p.unary()
	for p.accept("*", "/", "%") {
		p.unary()
	}
}

func (p *parser) unary() {
	for p.accept("-", "+") {
		if p.peek().is("-") {
			p.fail(p.peek(), "syntax", "")
		}
	}
	p.primary()
}

func (p *parser) primary() {
	t := p.peek()
	switch {
	case p.trigger() && (t.is(":") || p.transitions.when && t.is("NEW", "OLD")):
		p.transition()
	case t.kind == number:
		p.next()
	case t.kind == str:
		if p.next(); p.peek().kind == str {
			p.fail(p.peek(), "adjacent_strings", "join strings with ||")
		}
	case t.is("NULL"):
		p.next()
	case t.is("DATE", "TIMESTAMP", "TIME") && p.at(1).kind == str:
		p.next()
		p.next()
	case t.is("CASE"):
		p.caseExpression()
	case t.is("("):
		p.next()
		if p.peek().is("SELECT", "WITH") {
			fields, _ := p.fullQuery(false)
			if len(fields) != 1 {
				p.report(t, "column_count", "a scalar subquery returns one column")
			}
		} else {
			p.expression()
		}
		p.expect(")")
	case p.at(1).is("(") && (t.kind == quoted || t.kind == word):
		p.call()
	case p.isName(t):
		p.path()
	default:
		p.fail(t, "unsupported_expression", "")
	}
}

func (p *parser) caseExpression() {
	p.expect("CASE")
	if !p.peek().is("WHEN") {
		p.expression()
	}
	if !p.peek().is("WHEN") {
		p.fail(p.peek(), "syntax", "expected WHEN")
	}
	for p.accept("WHEN") {
		p.expression()
		p.expect("THEN")
		p.expression()
	}
	if p.accept("ELSE") {
		p.expression()
	}
	p.expect("END")
}

func (p *parser) path() {
	path := []token{p.next()}
	if p.peek().is("%") && p.at(1).is("NOTFOUND", "FOUND", "ISOPEN", "ROWCOUNT") {
		l, ok := p.lookup(p.fold(path[0]))
		if !(ok && l.kind == cursor) && !path[0].is("SQL") {
			p.report(path[0], "unknown_name", "expected a cursor")
		}
		p.next()
		p.next()
		return
	}
	for p.accept(".") {
		if t := p.peek(); t.kind != word && t.kind != quoted {
			p.fail(t, "syntax", "expected a name")
		}
		path = append(path, p.next())
	}
	if p.peek().is("(") {
		p.qualifiedCall(path)
		return
	}
	p.pend = append(p.pend, pending{path: path, query: p.query})
}

// qualifiedCall never returns normally. Packages and other schemas are out.
func (p *parser) qualifiedCall(path []token) {
	var parts []string
	for _, t := range path {
		parts = append(parts, strings.ToLower(t.text))
	}
	name := strings.Join(parts, ".")
	if p.in.Functions.Has(name) || strings.HasPrefix(name, "dbms_") || strings.HasPrefix(name, "utl_") || parts[0] == "sys" {
		p.fail(path[0], "function_not_allowed", dm8Hints[parts[0]])
	}
	p.fail(path[0], "qualified_reference", "call planned routines without a schema")
}

func (p *parser) call() {
	t := p.next()
	name := strings.ToLower(t.text)
	if _, ok := p.lookup(p.fold(t)); ok {
		p.report(t, "ambiguous_name", "a variable and a function share this name")
	}
	builtin := t.kind == word && p.in.Functions.Has(name)
	if t.kind == quoted || !dm8Safe[name] {
		if p.routine(t, builtin || t.kind == quoted && p.in.Functions.Has(name)) {
			return
		}
		code := "unknown_function"
		if p.in.Functions.Has(name) {
			code = "function_not_allowed"
		}
		p.report(t, code, dm8Hints[name])
		p.arguments()
		return
	}
	if !builtin {
		p.report(t, "unknown_function", "not exported by this target")
	}
	if _, ok := p.planned(t); ok {
		p.report(t, "shadowed_builtin", "a planned routine and a built-in share this name")
	}
	aggregate, window := dm8Aggregates[name], dm8Windows[name]
	if (aggregate || window) && p.query == nil {
		p.report(t, "aggregate_outside_query", "")
	}
	switch {
	case name == "cast":
		p.expect("(")
		p.expression()
		p.expect("AS")
		p.typeName()
		p.expect(")")
	case name == "extract":
		p.expect("(")
		if part := p.next(); !part.is("YEAR", "MONTH", "DAY", "HOUR", "MINUTE", "SECOND") {
			p.fail(part, "syntax", "expected a date part")
		}
		p.expect("FROM")
		p.expression()
		p.expect(")")
	case name == "trim":
		p.expect("(")
		sided := p.accept("BOTH", "LEADING", "TRAILING")
		if !(sided && p.accept("FROM")) {
			if p.expression(); p.accept("FROM") {
				p.expression()
			}
		} else {
			p.expression()
		}
		p.expect(")")
	case name == "position":
		p.expect("(")
		p.sum()
		if !p.accept("IN", ",") {
			p.fail(p.peek(), "syntax", "expected IN")
		}
		p.sum()
		p.expect(")")
	case dm8DateFunctions[name]:
		p.expect("(")
		if part := p.next(); part.kind != word || !dm8DateParts[part.key] {
			p.fail(part, "syntax", "expected a date part")
		}
		for p.accept(",") {
			p.expression()
		}
		p.expect(")")
	case name == "count" && p.at(1).is("*"):
		p.expect("(")
		p.next()
		p.expect(")")
	case aggregate:
		p.expect("(")
		p.accept("DISTINCT", "ALL")
		for {
			if p.expression(); !p.accept(",") {
				break
			}
		}
		p.expect(")")
		if p.accept("WITHIN") {
			p.expect("GROUP")
			p.expect("(")
			p.expect("ORDER")
			p.expect("BY")
			p.orderList(false)
			p.expect(")")
		}
	default:
		p.arguments()
	}
	if p.peek().is("OVER") {
		if !aggregate && !window {
			p.fail(p.peek(), "unsupported_expression", "")
		}
		p.next()
		p.expect("(")
		if p.accept("PARTITION") {
			p.expect("BY")
			for {
				if p.expression(); !p.accept(",") {
					break
				}
			}
		}
		if p.accept("ORDER") {
			p.expect("BY")
			p.orderList(false)
		}
		if !p.peek().is(")") {
			p.fail(p.peek(), "unsupported_expression", "window frames are not supported")
		}
		p.next()
	} else if window {
		p.fail(p.peek(), "syntax", "expected OVER")
	}
}

func (p *parser) arguments() int {
	p.expect("(")
	if p.accept(")") {
		return 0
	}
	n := 0
	for {
		p.expression()
		if n++; p.peek().is("=>") {
			p.fail(p.peek(), "unsupported_expression", "pass arguments by position")
		}
		if !p.accept(",") {
			break
		}
	}
	p.expect(")")
	return n
}

type callee struct {
	required, total int
}

// planned finds a routine from the context, or the object itself.
func (p *parser) planned(t token) (callee, bool) {
	c := p.in.Context
	key := p.fold(t)
	for _, r := range c.Routines {
		if p.exact(r.Name) == key && r.Kind == "scalar_function" {
			out := callee{total: len(r.Parameters)}
			for _, a := range r.Parameters {
				if !a.HasDefault {
					out.required++
				}
			}
			return out, true
		}
	}
	if !p.trigger() && p.exact(c.Target.Name) == key && contains(c.Source.Features, "self_recursive") {
		return callee{len(c.Target.Parameters), len(c.Target.Parameters)}, true
	}
	return callee{}, false
}

func (p *parser) routine(t token, builtin bool) bool {
	r, ok := p.planned(t)
	if !ok {
		return false
	}
	if builtin {
		p.report(t, "shadowed_builtin", "a planned routine and a built-in share this name")
	}
	if n := p.arguments(); n < r.required || n > r.total {
		p.report(t, "argument_count", "the routine takes "+strconv.Itoa(r.total)+" arguments")
	}
	return true
}

// settle resolves the collected names once every FROM clause is known.
func (p *parser) settle() {
	if p.query != nil {
		return
	}
	for _, n := range p.pend {
		p.bind(n)
	}
	p.pend = nil
}

func (p *parser) bind(n pending) {
	t := n.path[0]
	key := p.fold(t)
	if len(n.path) > 2 {
		p.report(t, "qualified_reference", "use the alias of a planned table")
		return
	}
	if len(n.path) == 2 {
		col := n.path[1]
		for q := n.query; q != nil; q = q.outer {
			for _, s := range q.sources {
				if s.name == key {
					if s.columns != nil && !contains(s.columns, p.fold(col)) {
						p.report(col, "unknown_column", "")
					}
					return
				}
			}
		}
		if l, ok := p.lookup(key); ok && (l.kind == record || l.kind == cursor) {
			if l.kind == cursor || !contains(l.fields, p.fold(col)) {
				p.report(col, "unknown_column", "")
			}
			return
		}
		if col.is("NEXTVAL", "CURRVAL") {
			p.report(t, "sequence_reference", "")
			return
		}
		p.report(t, "qualified_reference", "the prefix is neither an alias nor a record")
		return
	}
	columns, unknown := 0, false
	for q := n.query; q != nil && columns == 0; q = q.outer {
		for _, s := range q.sources {
			if contains(s.columns, key) {
				columns++
			}
			unknown = unknown || s.columns == nil
		}
	}
	l, isLocal := p.lookup(key)
	switch {
	case columns > 1:
		p.report(t, "ambiguous_name", "qualify the column")
	case columns == 1 && isLocal:
		p.report(t, "ambiguous_name", "a column and a variable share this name")
	case columns == 1:
	case n.order && contains(n.query.outputs, key):
	case isLocal && (l.kind == variable || l.kind == constant):
	case isLocal:
		p.report(t, "not_a_value", "")
	case t.is("SQLCODE", "SQLERRM"):
		if p.catch == 0 {
			p.report(t, "outside_handler", "")
		}
	case t.kind == word && dm8Niladic[strings.ToLower(t.text)] && p.in.Functions.Has(t.text):
	case p.in.Functions.Has(t.text):
		// The server resolves many functions without parentheses.
		p.report(t, "function_not_allowed", dm8Hints[strings.ToLower(t.text)])
	case unknown:
		// An unknown relation was already reported.
	default:
		p.report(t, "unknown_name", "")
	}
}
