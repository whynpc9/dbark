package sqlsyntax

import (
	"strings"
	"unicode/utf8"
)

type parser struct {
	lexer
	tok        token
	end, depth int
	calls      bool
}

// Parse accepts one entire definition or returns a *Rejection and no tree.
// It never executes SQL, expands stars, or resolves names by spelling alone.
func Parse(src Source) (*Tree, error) { return parse(src, false) }

// ParseCalls admits two-part scalar calls for catalog binding. Other
// consumers keep the original closed grammar, including manual overrides.
func ParseCalls(src Source) (*Tree, error) { return parse(src, src.Dialect == SQLServer) }

func parse(src Source, calls bool) (tree *Tree, err error) {
	defer func() {
		if v := recover(); v != nil {
			r, ok := v.(rejected)
			if !ok {
				panic(v)
			}
			line, col := position(src.SQL[:r.span.Start])
			tree = nil
			err = &Rejection{r.span, src.ID, r.reason, line, col}
		}
	}()
	if src.Dialect != PostgreSQL && src.Dialect != SQLServer {
		reject("dialect", Span{})
	}
	if len(src.SQL) > maxBytes {
		reject("byte_limit", Span{maxBytes, maxBytes})
	}
	for i := 0; i < len(src.SQL); {
		r, n := utf8.DecodeRuneInString(src.SQL[i:])
		if r == 0 || r == utf8.RuneError && n == 1 {
			reject("encoding", Span{i, i + 1})
		}
		i += n
	}
	p := parser{lexer: lexer{Source: src}, calls: calls}
	p.advance()
	tree = &Tree{Dialect: src.Dialect, Kind: src.Kind}
	switch src.Kind {
	case View:
		tree.Query = p.query()
		if p.take(";") && p.tok.kind != "eof" {
			reject("multiple_statements", p.tok.Span)
		}
	case Check:
		tree.Expr = p.predicate(scope{})
	case Generated, Default:
		tree.Expr = p.expr(0, scope{})
	default:
		reject("kind", Span{})
	}
	if p.tok.kind != "eof" {
		p.fail("unexpected_token")
	}
	return tree, nil
}

func position(text string) (int, int) {
	return advancePosition(text, 1, 1)
}

func advancePosition(text string, line, col int) (int, int) {
	var prev rune
	for _, c := range text {
		switch c {
		case '\r':
			line++
			col = 1
		case '\n':
			if prev != '\r' {
				line++
			}
			col = 1
		default:
			col++
		}
		prev = c
	}
	return line, col
}

func (p *parser) advance() token {
	t := p.tok
	p.end = t.End
	p.tok = p.next()
	return t
}

func (p *parser) take(key string) bool {
	if p.tok.key != key {
		return false
	}
	p.advance()
	return true
}

func (p *parser) require(key string) {
	if !p.take(key) {
		if key == ")" {
			p.fail("expected_close")
		}
		p.fail("expected_" + strings.ToLower(key))
	}
}

func (p *parser) fail(reason string) {
	switch p.tok.key {
	case "SELECT", "EXISTS":
		reason = "subquery"
	case "WITH":
		reason = "cte"
	case "UNION", "EXCEPT", "INTERSECT":
		reason = "set_operation"
	case "TOP", "LIMIT", "OFFSET", "FETCH":
		reason = "pagination"
	case "ORDER":
		reason = "ordering"
	case "WINDOW", "OVER":
		reason = "window"
	case "ALL", "DISTINCT":
		reason = "set_quantifier"
	case "APPLY", "OUTER":
		reason = "apply"
	case "LATERAL":
		reason = "dynamic_source"
	case "CROSS", "RIGHT", "FULL", "NATURAL":
		reason = "join_type"
	case "ILIKE", "LIKE", "IN", "BETWEEN", "COLLATE":
		reason = "operator"
	}
	reject(reason, p.tok.Span)
}

func (p *parser) identifier() bool {
	if p.tok.kind == "quoted" {
		return true
	}
	if p.tok.kind != "word" {
		return false
	}
	switch p.tok.key {
	case "SELECT", "FROM", "AS", "WHERE", "INNER", "OUTER", "LEFT", "RIGHT", "FULL", "CROSS", "NATURAL", "JOIN", "ON", "USING",
		"GROUP", "BY", "HAVING", "ORDER", "ASC", "DESC", "ALL", "DISTINCT", "TOP", "FETCH", "LIMIT", "OFFSET", "INTO", "UNION", "EXCEPT", "INTERSECT",
		"WITH", "RECURSIVE", "WINDOW", "OVER", "PARTITION", "FILTER", "WITHIN", "APPLY", "LATERAL", "VALUES", "TABLE", "ONLY", "TABLESAMPLE",
		"AND", "OR", "NOT", "IS", "NULL", "TRUE", "FALSE", "LIKE", "ILIKE", "IN", "BETWEEN", "EXISTS", "COLLATE", "ANY", "SOME",
		"CASE", "WHEN", "THEN", "ELSE", "END", "CAST", "CONVERT", "DEFAULT", "CURRENT_TIMESTAMP", "CURRENT_TIME", "CURRENT_DATE",
		"CURRENT_USER", "SESSION_USER", "SYSTEM_USER", "USER", "CURRENT_ROLE", "CURRENT_SCHEMA", "CURRENT_CATALOG", "LOCALTIME", "LOCALTIMESTAMP",
		"CREATE", "VIEW", "ALTER", "REPLACE", "MATERIALIZED", "DROP", "UPDATE", "DELETE", "INSERT", "MERGE", "EXEC", "EXECUTE", "TRUNCATE", "GO",
		"FOR", "NEXT", "OPTION", "PIVOT", "UNPIVOT", "RETURNING", "ROLLUP", "CUBE", "GROUPING", "QUALIFY", "LOCK", "AT":
		return false
	}
	return true
}

func (p *parser) ident() Identifier {
	if !p.identifier() {
		p.fail("expected_identifier")
	}
	t := p.advance()
	return Identifier{t.Span, t.text, t.kind == "quoted"}
}

// A relation can have a schema. A column can also have a relation qualifier.
// Count the wildcard as the last part of a column reference.
func (p *parser) name(limit int, allowStar bool) (Name, bool) {
	n := Name{p.ident()}
	for p.take(".") {
		if len(n) == limit || p.tok.key == "." {
			reject("cross_database", Span{n[0].Start, p.tok.End})
		}
		if allowStar && p.take("*") {
			return n, true
		}
		n = append(n, p.ident())
	}
	return n, false
}

func (p *parser) alias() *Identifier {
	if p.take("AS") || p.identifier() {
		id := p.ident()
		return &id
	}
	return nil
}

func (p *parser) relation() Relation {
	if p.tok.key == "(" {
		reject("subquery", p.tok.Span)
	}
	name, _ := p.name(2, false)
	if p.tok.key == "(" {
		reject("dynamic_source", Span{name[0].Start, p.end})
	}
	r := Relation{name, p.alias()}
	if p.tok.key == "WITH" {
		reject("table_hint", p.tok.Span)
	}
	return r
}

func (p *parser) query() *Query {
	q := &Query{}
	if p.take("CREATE") {
		if p.take("OR") {
			if p.Dialect == SQLServer {
				p.require("ALTER")
			} else {
				p.require("REPLACE")
			}
		}
		if p.tok.key == "MATERIALIZED" {
			reject("materialized_view", p.tok.Span)
		}
		p.viewHeader(q)
	} else if p.Dialect == SQLServer && p.take("ALTER") {
		p.viewHeader(q)
	}
	p.require("SELECT")
	for {
		var item Projection
		if p.tok.key == "*" {
			item.Expr = &Expr{Span: p.advance().Span, Kind: "star"}
		} else {
			item.Expr = p.expr(0, scope{allowAggregates: true})
		}
		if item.Expr.Kind != "star" {
			item.Alias = p.alias()
		}
		q.Select = append(q.Select, item)
		if !p.take(",") {
			break
		}
	}
	if p.take("FROM") {
		r := p.relation()
		q.From = &r
		for p.tok.key == "INNER" || p.tok.key == "LEFT" || p.tok.key == "JOIN" {
			kind := "INNER"
			if p.take("LEFT") {
				p.take("OUTER")
				kind = "LEFT"
			} else {
				p.take("INNER")
			}
			p.require("JOIN")
			right := p.relation()
			p.require("ON")
			q.Joins = append(q.Joins, Join{kind, right, p.predicate(scope{})})
		}
	} else {
		for _, item := range q.Select {
			if item.Expr.Kind == "star" {
				reject("star_without_source", item.Expr.Span)
			}
		}
	}
	if p.take("WHERE") {
		q.Where = p.predicate(scope{})
	}
	if p.take("GROUP") {
		p.require("BY")
		for {
			q.GroupBy = append(q.GroupBy, p.expr(0, scope{}))
			if !p.take(",") {
				break
			}
		}
	}
	return q
}

func (p *parser) viewHeader(q *Query) {
	p.require("VIEW")
	q.Name, _ = p.name(2, false)
	if p.take("(") {
		for {
			q.Columns = append(q.Columns, p.ident())
			if !p.take(",") {
				break
			}
		}
		p.require(")")
	}
	if p.tok.key == "WITH" {
		reject("view_option", p.tok.Span)
	}
	p.require("AS")
}
