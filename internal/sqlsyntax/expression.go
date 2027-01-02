package sqlsyntax

import (
	"strconv"
	"strings"
)

// A searched CASE in the SELECT list is both a predicate context and
// eligible for aggregates. Entering an aggregate's argument clears both.
type scope struct {
	allowAggregates bool
	predicate       bool
}

const comparisonLevel = 5

// Higher levels bind more tightly. NOT is between comparison and AND.
// PostgreSQL's || has lower precedence than +, and :: binds before unary -.
func precedence(op string) int {
	switch op {
	case "OR":
		return 1
	case "AND":
		return 2
	case "IS":
		return 4
	case "=", "<", ">", "<=", ">=", "<>", "!=":
		return comparisonLevel
	case "||":
		return 6
	case "+", "-":
		return 7
	case "*", "/", "%":
		return 8
	case "::":
		return 10
	}
	return -1
}

func (p *parser) predicate(ctx scope) *Expr {
	ctx.predicate = true
	e := p.expr(0, ctx)
	p.requirePredicate(e)
	return e
}

// PostgreSQL also admits boolean columns. Their types need catalog binding.
func (p *parser) requirePredicate(e *Expr) {
	if p.Dialect == SQLServer && !isPredicate(e) {
		reject("expected_predicate", e.Span)
	}
}

func isPredicate(e *Expr) bool {
	return e.Kind == "is_null" || e.Kind == "unary" && e.Text == "NOT" || e.Kind == "binary" && precedence(e.Text) <= comparisonLevel
}

func (p *parser) expr(min int, ctx scope) *Expr {
	p.depth++
	if p.depth > maxDepth {
		reject("depth_limit", p.tok.Span)
	}
	defer func() { p.depth-- }()

	left := p.atom(ctx)
	// Comparisons are non-associative within this expression. Parentheses
	// start a new expression, so PostgreSQL can use (a > b) as a value.
	previousComparison := false
	for {
		op := p.tok
		level := precedence(op.key)
		if level < min {
			return left
		}
		if left.Kind == "star" {
			reject("star_context", left.Span)
		}
		if p.Dialect == SQLServer && !ctx.predicate && level <= comparisonLevel {
			if ctx.allowAggregates && op.key == "=" {
				reject("tsql_assignment", op.Span)
			}
			reject("predicate_context", op.Span)
		}
		if previousComparison && level == comparisonLevel || p.Dialect == SQLServer && level >= 4 && isPredicate(left) {
			reject("chained_predicate", op.Span)
		}
		previousComparison = level == comparisonLevel
		p.advance()
		switch op.key {
		case "::":
			left = p.cast(left.Start, left, false)
		case "IS":
			test := "IS NULL"
			if p.take("NOT") {
				test = "IS NOT NULL"
			}
			p.require("NULL")
			left = &Expr{Span: Span{left.Start, p.end}, Kind: "is_null", Text: test, Args: []*Expr{left}}
		default:
			right := p.expr(level+1, ctx)
			if level <= 2 {
				p.requirePredicate(left)
				p.requirePredicate(right)
			} else if p.Dialect == SQLServer && isPredicate(right) {
				reject("predicate_context", right.Span)
			}
			left = &Expr{Span: Span{left.Start, right.End}, Kind: "binary", Text: op.key, Args: []*Expr{left, right}}
		}
	}
}

func (p *parser) atom(ctx scope) *Expr {
	t := p.tok
	switch t.kind {
	case "number", "string", "national_string":
		p.advance()
		return &Expr{Span: t.Span, Kind: t.kind, Text: t.text}
	}
	switch t.key {
	case "NULL":
		p.advance()
		return &Expr{Span: t.Span, Kind: "null"}
	case "TRUE", "FALSE":
		if p.Dialect != PostgreSQL {
			p.fail("dialect_literal")
		}
		p.advance()
		return &Expr{Span: t.Span, Kind: "boolean", Text: t.key}
	case "(":
		p.advance()
		e := p.expr(0, ctx)
		p.require(")")
		e.Span = Span{t.Start, p.end}
		return e
	case "+", "-", "NOT":
		p.advance()
		level := 9
		// SQL Server groups -a*b as -(a*b), PostgreSQL as (-a)*b.
		if p.Dialect == SQLServer {
			level = 8
		}
		if t.key == "NOT" {
			level = 3
			if p.Dialect == SQLServer && !ctx.predicate {
				reject("predicate_context", t.Span)
			}
		}
		arg := p.expr(level, ctx)
		if t.key == "NOT" {
			p.requirePredicate(arg)
		} else if p.Dialect == SQLServer && isPredicate(arg) {
			reject("predicate_context", arg.Span)
		}
		return &Expr{Span: Span{t.Start, p.end}, Kind: "unary", Text: t.key, Args: []*Expr{arg}}
	case "CAST":
		p.advance()
		p.require("(")
		arg := p.expr(0, ctx)
		p.require("AS")
		return p.cast(t.Start, arg, true)
	case "CASE":
		return p.caseExpr(ctx)
	case "CURRENT_TIMESTAMP":
		p.requireDefault(t)
		p.advance()
		return &Expr{Span: t.Span, Kind: "builtin", Text: t.key}
	case "NEXT":
		if p.Dialect != SQLServer {
			p.fail("dialect_sequence")
		}
		p.requireDefault(t)
		p.advance()
		p.require("VALUE")
		p.require("FOR")
		name, _ := p.name(2, false)
		return &Expr{Span: Span{t.Start, p.end}, Kind: "sequence", Name: name}
	}

	if !p.identifier() {
		p.fail("expected_expression")
	}
	name, star := p.name(3, true)
	span := Span{t.Start, p.end}
	if star {
		if !ctx.allowAggregates || p.depth != 1 {
			reject("star_context", span)
		}
		return &Expr{Span: span, Kind: "star", Name: name}
	}
	if p.tok.key == "(" {
		if p.calls && len(name) == 2 {
			p.advance()
			e := &Expr{Kind: "call", Name: name}
			if !p.take(")") {
				for {
					e.Args = append(e.Args, p.expr(0, scope{}))
					if !p.take(",") {
						break
					}
				}
				p.require(")")
			}
			e.Span = Span{t.Start, p.end}
			return e
		}
		// Quoted and schema-qualified functions require explicit binding,
		// even when the last component spells an allowed aggregate.
		if len(name) != 1 || name[0].Quoted {
			reject("function", span)
		}
		return p.call(t, ctx)
	}
	if p.Kind == Default {
		reject("default_column", span)
	}
	return &Expr{Span: span, Kind: "column", Name: name}
}

func (p *parser) requireDefault(t token) {
	if p.Kind != Default {
		reject("default_context", t.Span)
	}
}

func (p *parser) call(t token, ctx scope) *Expr {
	e := &Expr{Text: t.key}
	switch t.key {
	case "COUNT", "MIN", "MAX", "SUM", "AVG":
		if !ctx.allowAggregates {
			reject("aggregate_context", t.Span)
		}
		e.Kind = "aggregate"
		p.require("(")
		if t.key == "COUNT" && p.tok.key == "*" {
			e.Args = []*Expr{{Span: p.advance().Span, Kind: "star"}}
		} else {
			e.Args = []*Expr{p.expr(0, scope{})}
		}
	case "ROW_NUMBER", "RANK", "DENSE_RANK", "LAG", "LEAD":
		reject("window", t.Span)
	case "NEXTVAL":
		if p.Dialect != PostgreSQL {
			reject("function", t.Span)
		}
		p.requireDefault(t)
		p.require("(")
		s := p.tok
		if s.kind != "string" || !simpleSequence(s.text) {
			reject("sequence_name", s.Span)
		}
		p.advance()
		e.Kind = "sequence"
		e.Args = []*Expr{{Span: s.Span, Kind: "string", Text: s.text}}
		if p.take("::") {
			p.require("REGCLASS")
		}
	default:
		sqlTimeOrUUID := p.Dialect == SQLServer && (t.key == "GETDATE" || t.key == "SYSUTCDATETIME" || t.key == "NEWID")
		pgTimeOrUUID := p.Dialect == PostgreSQL && (t.key == "NOW" || t.key == "GEN_RANDOM_UUID")
		if !sqlTimeOrUUID && !pgTimeOrUUID {
			reject("function", t.Span)
		}
		p.requireDefault(t)
		e.Kind = "builtin"
		p.require("(")
	}
	p.require(")")
	e.Span = Span{t.Start, p.end}
	return e
}

// Only accept unquoted [schema.]sequence regclass literals. No dynamic SQL
// or sequence evaluation. The catalog must still resolve this reference.
func simpleSequence(s string) bool {
	if strings.Count(s, ".") > 1 {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if part == "" {
			return false
		}
		for i, c := range part {
			if c != '_' && !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && c >= '0' && c <= '9') {
				return false
			}
		}
	}
	return true
}

func (p *parser) caseExpr(ctx scope) *Expr {
	start := p.advance().Start
	e := &Expr{Kind: "case"}
	// Only a searched WHEN needs predicate syntax. The input, simple WHEN
	// operands, and THEN/ELSE results are scalar expressions in T-SQL.
	ctx.predicate = false
	simple := p.tok.key != "WHEN"
	if simple {
		e.Args = append(e.Args, p.expr(0, ctx))
	}
	if p.tok.key != "WHEN" {
		p.fail("expected_when")
	}
	for p.tok.key == "WHEN" {
		when := p.advance()
		var test *Expr
		if simple {
			test = p.expr(0, ctx)
		} else {
			test = p.predicate(ctx)
		}
		p.require("THEN")
		result := p.expr(0, ctx)
		e.Args = append(e.Args, &Expr{Span: Span{when.Start, p.end}, Kind: "when", Args: []*Expr{test, result}})
	}
	if p.tok.key == "ELSE" {
		start := p.advance().Start
		result := p.expr(0, ctx)
		e.Args = append(e.Args, &Expr{Span: Span{start, p.end}, Kind: "else", Args: []*Expr{result}})
	}
	p.require("END")
	e.Span = Span{start, p.end}
	return e
}

func (p *parser) cast(start int, arg *Expr, closing bool) *Expr {
	t := p.tok
	typ := t.key
	decimal := false
	length := false
	switch typ {
	case "SMALLINT", "INT", "INTEGER", "BIGINT", "DATE":
	case "DECIMAL", "NUMERIC":
		decimal = true
	case "VARCHAR", "CHAR", "NCHAR", "NVARCHAR":
		if p.Dialect == PostgreSQL && (typ == "NCHAR" || typ == "NVARCHAR") {
			reject("cast_type", t.Span)
		}
		length = true
	case "TEXT", "BOOLEAN", "TIMESTAMP":
		if p.Dialect != PostgreSQL {
			reject("cast_type", t.Span)
		}
	case "BIT", "DATETIME2":
		if p.Dialect != SQLServer {
			reject("cast_type", t.Span)
		}
	default:
		reject("cast_type", t.Span)
	}
	p.advance()
	if (decimal || length) && p.take("(") {
		n := p.typeInt(1, 1<<30)
		if decimal && n > 38 {
			reject("cast_precision", t.Span)
		}
		typ += "(" + strconv.Itoa(n)
		if decimal && p.take(",") {
			typ += "," + strconv.Itoa(p.typeInt(0, n))
		}
		p.require(")")
		typ += ")"
	}
	if closing {
		p.require(")")
	}
	return &Expr{Span: Span{start, p.end}, Kind: "cast", Text: typ, Args: []*Expr{arg}}
}

func (p *parser) typeInt(lo, hi int) int {
	n, err := strconv.Atoi(p.tok.text)
	if p.tok.kind != "number" || err != nil || n < lo || n > hi {
		p.fail("cast_modifier")
	}
	p.advance()
	return n
}
