package structure

import (
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// Expr contains no source spans, SQL fragments, or arbitrary
// literals. Both columns and function names require independent binding.
type Expr struct {
	Op      string  `json:"op"`
	Schema  string  `json:"schema,omitempty"`
	Name    string  `json:"name,omitempty"`
	Integer int64   `json:"integer,omitempty"`
	Args    []*Expr `json:"args,omitempty"`
}

// Parse is shared by SQL Server discovery and DM8 readback. Only the
// common subset with the same precedence and explicit parentheses is used.
func Parse(kind, text string) (*Expr, string) {
	return parse(kind, text, sqlsyntax.SQLServer, false)
}

func ParseCalls(kind, text string) (*Expr, string) {
	return parse(kind, text, sqlsyntax.SQLServer, true)
}

func parse(kind, text string, dialect sqlsyntax.Dialect, calls bool) (*Expr, string) {
	k := sqlsyntax.Generated
	switch kind {
	case Default:
		k = sqlsyntax.Default
	case Check, Index:
		k = sqlsyntax.Check
	}
	parseSQL := sqlsyntax.Parse
	if calls && kind != Index {
		parseSQL = sqlsyntax.ParseCalls
	}
	tree, err := parseSQL(sqlsyntax.Source{Kind: k, Dialect: dialect, SQL: text})
	if err != nil {
		return nil, err.(*sqlsyntax.Rejection).Reason
	}
	e := normalize(tree.Expr, 0)
	if e == nil {
		return nil, "outside_integer_subset"
	}
	return e, ""
}

func (d *Rule) Parse(text string) {
	d.parse(text, sqlsyntax.SQLServer, false)
}

func (d *Rule) ParseCalls(text string) {
	d.parse(text, sqlsyntax.SQLServer, true)
}

func (d *Rule) ParsePostgres(text string) {
	d.parse(text, sqlsyntax.PostgreSQL, false)
}

func (d *Rule) parse(text string, dialect sqlsyntax.Dialect, calls bool) {
	d.RejectedHash = ""
	d.Expression, d.Rejected = parse(d.Kind, text, dialect, calls)
	if calls && d.Rejected != "" {
		// No stored call means no new protocol. Preserve the same
		// rejection a later v5 reinspection would produce.
		d.Expression, d.Rejected = Parse(d.Kind, text)
	}
	if d.Rejected != "" {
		// Bind even an opaque exclusion to the reviewed definition. Do not
		// copy unsupported expressions (which may contain secrets) to JSON.
		d.RejectedHash = sqlsyntax.TokenDigest(sqlsyntax.Source{Dialect: dialect, SQL: text})
	}
}

// Only a whole NEXT VALUE FOR expression qualifies. The planner separately
// requires its resolved object ID and binds the mapped name.
func (d *Rule) SequenceDefault(text string) bool {
	if d.Kind != Default || !strings.Contains(strings.ToUpper(text), "NEXT") {
		return false
	}
	tree, err := sqlsyntax.Parse(sqlsyntax.Source{Kind: sqlsyntax.Default, Dialect: sqlsyntax.SQLServer, SQL: text})
	if err != nil || tree.Expr.Kind != "sequence" || len(tree.Expr.Name) != 2 {
		return false
	}
	d.Sequence = &SequenceName{Schema: tree.Expr.Name[0].Text, Name: tree.Expr.Name[1].Text}
	return true
}

func normalize(x *sqlsyntax.Expr, depth int) *Expr {
	if x == nil || depth > 12 {
		return nil
	}
	e := &Expr{Op: x.Text}
	switch x.Kind {
	case "column":
		if len(x.Name) != 1 {
			return nil
		}
		return &Expr{Op: "column", Name: x.Name[0].Text}
	case "number":
		n, err := strconv.ParseInt(x.Text, 10, 64)
		if err != nil || n < 0 {
			return nil
		}
		return &Expr{Op: "integer", Integer: n}
	case "binary", "is_null", "unary", "call":
		if x.Kind == "call" {
			e.Op, e.Schema, e.Name = "call", x.Name[0].Text, x.Name[1].Text
		}
		for _, a := range x.Args {
			sub := normalize(a, depth+1)
			if sub == nil {
				return nil
			}
			e.Args = append(e.Args, sub)
		}
		if x.Kind == "unary" && (x.Text == "+" || x.Text == "-") {
			if e.Args[0].Op != "integer" {
				return nil
			}
			if x.Text == "-" {
				e.Args[0].Integer = -e.Args[0].Integer
			}
			return e.Args[0]
		}
		// DM8 reports <> as != and IS NOT NULL as NOT (x IS NULL).
		if e.Op == "!=" {
			e.Op = "<>"
		}
		if e.Op == "NOT" {
			return e.Args[0].Negated()
		}
		switch e.Op {
		case "call", "+", "-", "*", "=", "<>", "<", ">", "<=", ">=", "AND", "OR", "NOT", "IS NULL", "IS NOT NULL":
			return e
		}
	}
	return nil
}

// Negated pushes NOT down to the comparison nodes using SQL three-valued
// logic. DM8 rev244896 can return NULL rows for NOT (x IS NULL OR x>=0)
// in a compound WHERE with an index. Never delegate that rewrite to it.
func (e *Expr) Negated() *Expr {
	if e == nil {
		return nil
	}
	opposite := map[string]string{"=": "<>", "<>": "=", "<": ">=", ">=": "<", ">": "<=", "<=": ">",
		"IS NULL": "IS NOT NULL", "IS NOT NULL": "IS NULL", "AND": "OR", "OR": "AND"}
	op, ok := opposite[e.Op]
	if !ok {
		return nil
	}
	if e.Op == "AND" || e.Op == "OR" {
		if len(e.Args) != 2 {
			return nil
		}
		return &Expr{Op: op, Args: []*Expr{e.Args[0].Negated(), e.Args[1].Negated()}}
	}
	return &Expr{Op: op, Args: e.Args}
}

func (e *Expr) Calls() []*Expr {
	var out []*Expr
	var visit func(*Expr)
	visit = func(x *Expr) {
		if x == nil {
			return
		}
		if x.Op == "call" {
			out = append(out, x)
		}
		for _, a := range x.Args {
			visit(a)
		}
	}
	visit(e)
	return out
}

// Bind renames only proven column nodes, never parts of an identifier.
// The caller supplies the allowed column types via the lookup.
func (e *Expr) Bind(lookup func(string) (string, bool)) (*Expr, bool) {
	if e == nil {
		return nil, false
	}
	b := *e
	if e.Op == "column" {
		name, ok := lookup(e.Name)
		if !ok {
			return nil, false
		}
		b.Name = name
	}
	b.Args = nil
	for _, a := range e.Args {
		v, ok := a.Bind(lookup)
		if !ok {
			return nil, false
		}
		b.Args = append(b.Args, v)
	}
	return &b, true
}

// SQL never emits operator or literal text outside the closed grammar.
// It also validates the arity of a decoded expression before rendering.
func (e *Expr) SQL() (string, error) {
	if e == nil || (e.Op == "call") != (e.Schema != "") {
		return "", artifact.ErrInvalid
	}
	args := make([]string, len(e.Args))
	for i, a := range e.Args {
		s, err := a.SQL()
		if err != nil {
			return "", err
		}
		args[i] = s
	}
	switch e.Op {
	case "call":
		if e.Name != "" && e.Schema != "" && !strings.ContainsRune(e.Schema+e.Name, 0) {
			return Quote(e.Schema) + "." + Quote(e.Name) + "(" + strings.Join(args, ",") + ")", nil
		}
	case "integer":
		if len(args) == 0 {
			return strconv.FormatInt(e.Integer, 10), nil
		}
	case "column":
		if len(args) == 0 && e.Name != "" && !strings.ContainsRune(e.Name, 0) {
			return Quote(e.Name), nil
		}
	case "IS NULL", "IS NOT NULL":
		if len(args) == 1 {
			return "(" + args[0] + " " + e.Op + ")", nil
		}
	case "NOT":
		if len(args) == 1 {
			return "(NOT " + args[0] + ")", nil
		}
	case "+", "-", "*", "=", "<>", "<", ">", "<=", ">=", "AND", "OR":
		if len(args) == 2 {
			return "(" + args[0] + " " + e.Op + " " + args[1] + ")", nil
		}
	}
	return "", artifact.ErrInvalid
}
