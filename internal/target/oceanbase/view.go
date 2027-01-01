//go:build oceanbase

package oceanbase

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// OceanBase expands the wrapper's star, sometimes qualifies view fields
// with their database, and parenthesizes the left spine of a join. Check
// the stored query too. A matching alias alone cannot prove a lost CREATE.
func (d step) matchesView(ddl string) bool {
	token := quote(d.token)
	fields := make([]string, len(d.entry.Names.Columns))
	for i, c := range d.entry.Names.Columns {
		col := quote(c.Name)
		fields[i] = token + "." + col + " AS " + col
	}
	prefix := "CREATE VIEW " + quote(d.name) + " AS select " + strings.Join(fields, ",") + " from ("
	body, head := strings.CutPrefix(ddl, prefix)
	body, tail := strings.CutSuffix(body, ") "+token)
	if !head || !tail {
		return false
	}
	parse := func(sql string) *sqlsyntax.Query {
		// Both strings use the closed projection/predicate grammar with
		// ANSI quoted identifiers. No target SQL is executed here.
		tree, err := sqlsyntax.Parse(sqlsyntax.Source{Dialect: sqlsyntax.PostgreSQL, Kind: sqlsyntax.View, SQL: sql})
		if err != nil {
			return nil
		}
		return tree.Query
	}
	a, b := parse(d.query), parse(flattenJoins(body))
	if a == nil || b == nil || a.From == nil || b.From == nil || len(b.Name)+len(b.Columns)+len(b.GroupBy) != 0 {
		return false
	}
	name := func(a, b sqlsyntax.Name) bool {
		return slices.EqualFunc(a, b, func(i, j sqlsyntax.Identifier) bool { return i.Quoted == j.Quoted && i.Text == j.Text })
	}
	alias := func(i, j *sqlsyntax.Identifier) bool {
		return i != nil && j != nil && i.Text == j.Text && i.Quoted == j.Quoted
	}
	relation := func(x, y sqlsyntax.Relation) bool { return name(x.Name, y.Name) && alias(x.Alias, y.Alias) }
	var same func(*sqlsyntax.Expr, *sqlsyntax.Expr) bool
	same = func(x, y *sqlsyntax.Expr) bool {
		if x == nil || y == nil {
			return x == y
		}
		n := y.Name
		if y.Kind == "column" && len(n) == 3 && n[0].Text == d.namespace {
			n = n[1:]
		}
		// MySQL can store either spelling of the not-equal operator.
		equalText := x.Text == y.Text || x.Kind == "binary" &&
			(x.Text == "!=" && y.Text == "<>" || x.Text == "<>" && y.Text == "!=")
		return x.Kind == y.Kind && equalText && name(x.Name, n) && slices.EqualFunc(x.Args, y.Args, same)
	}
	return relation(*a.From, *b.From) && same(a.Where, b.Where) &&
		slices.EqualFunc(a.Select, b.Select, func(x, y sqlsyntax.Projection) bool { return alias(x.Alias, y.Alias) && same(x.Expr, y.Expr) }) &&
		slices.EqualFunc(a.Joins, b.Joins, func(x, y sqlsyntax.Join) bool {
			return x.Kind == y.Kind && relation(x.Right, y.Right) && same(x.On, y.On)
		})
}

// Remove only the parentheses surrounding the left-associated FROM
// relations. Parentheses inside identifiers and predicates are data.
func flattenJoins(body string) string {
	var out strings.Builder
	var quoted bool
	var groups, depth int
	start := -1
	for i := 0; i < len(body); i++ {
		if body[i] == '"' {
			quoted = !quoted
		}
		if !quoted {
			switch body[i] {
			case '(':
				if depth == 0 && start == -1 && strings.HasSuffix(body[:i], " from ") {
					start = i
				}
				if start >= 0 && i == start+groups {
					groups++
					continue
				}
				depth++
			case ')':
				if depth == 0 && groups > 0 {
					groups--
					continue
				}
				depth--
			}
		}
		out.WriteByte(body[i])
	}
	if groups != 0 || depth != 0 || quoted {
		return ""
	}
	return out.String()
}
