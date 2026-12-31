// Package sqlsyntax parses the explicitly allowed source grammar. A successful
// parse still needs catalog binding, type checks and target compilation.
package sqlsyntax

import "fmt"

const Grammar = "view_subset_v1"

type Dialect string
type Kind string

const (
	SQLServer  Dialect = "sqlserver"
	PostgreSQL Dialect = "postgresql"

	View      Kind = "view"
	Default   Kind = "default"
	Check     Kind = "check"
	Generated Kind = "generated"
)

// Source is a single catalog definition. ID is the caller's stable object ID.
type Source struct {
	ID      string
	Dialect Dialect
	Kind    Kind
	SQL     string
}

// Span is a half-open byte interval in Source.SQL, before any unquoting.
type Span struct{ Start, End int }

// Rejection locates the offending construct without logging SQL or literals.
// Line and Column count from one, in Unicode code points.
type Rejection struct {
	Span
	ID, Reason   string
	Line, Column int
}

func (r *Rejection) Error() string {
	return fmt.Sprintf("%s: %s at %d:%d", Grammar, r.Reason, r.Line, r.Column)
}

type Identifier struct {
	Span
	Text   string
	Quoted bool
}

type Name []Identifier

// Tree holds either a query or a standalone DEFAULT, CHECK or generated
// expression. Treat the tree as sensitive, just like the input definition.
type Tree struct {
	Dialect Dialect
	Kind    Kind
	Query   *Query
	Expr    *Expr
}

type Query struct {
	Name    Name // empty for a bare SELECT, as returned by pg_get_viewdef
	Columns []Identifier
	Select  []Projection
	From    *Relation
	Joins   []Join // applied in source order, left associative
	Where   *Expr
	GroupBy []*Expr
}

type Projection struct {
	Expr  *Expr
	Alias *Identifier
}

type Relation struct {
	Name  Name
	Alias *Identifier
}

type Join struct {
	Kind  string // INNER or LEFT
	Right Relation
	On    *Expr
}

// Expr preserves numeric lexemes, decoded strings, and qualified names.
// Operators, builtins and cast types use uppercase ASCII. "case" has an
// optional base expression, then "when" pairs and an optional "else" node.
// A star is retained for expansion against the frozen source catalog.
type Expr struct {
	Span
	Kind string
	Text string
	Name Name
	Args []*Expr
}
