package plan

import (
	"slices"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

type viewRelation struct {
	source                   *Entry
	schema, name, alias, sql string
	nullable                 bool
}

type viewField struct {
	name, sql string
	col       catalog.Column
}

type viewBinder struct {
	contract     Contract
	calls        map[*sqlsyntax.Expr]string
	def          sqlsyntax.ViewDefinition
	manual, fold bool
	namespace    string
	names        map[string]string
	output       *Entry
	byID         map[string]*Entry
	plan         *ViewPlan
	relations    []viewRelation
	fields       map[*sqlsyntax.Expr][]viewField
	failure      *sqlsyntax.ViewProblem
}

func (b *viewBinder) fail(span sqlsyntax.Span, construct, reason string) {
	if b.failure == nil {
		b.failure = b.def.Problem(span, construct, reason)
	}
}

func (b *viewBinder) same(a, z string) bool {
	if a == z {
		return true
	}
	// Only fold ASCII in a case-insensitive source catalog. Never guess
	// accent, locale, normalization or target case conversions.
	return b.fold && strings.EqualFold(a, z) && strings.IndexFunc(a+z, func(r rune) bool { return r > 127 }) < 0
}

func (b *viewBinder) matches(n sqlsyntax.Name, schema, name string) bool {
	switch len(n) {
	case 0:
		return true
	case 1:
		return b.same(n[0].Text, name)
	case 2:
		return b.same(n[0].Text, schema) && b.same(n[1].Text, name)
	}
	return false
}

func (b *viewBinder) relation(r sqlsyntax.Relation, left bool, used map[string]bool) {
	at := r.Name[0].Span
	var found viewRelation
	for _, id := range b.plan.Dependencies {
		o := b.byID[id]
		if o.Kind == scalarFunction {
			continue
		}
		schema, name := o.Schema, o.Name
		if b.manual {
			schema, name = b.namespace, o.PhysicalName()
		}
		if !b.matches(r.Name, schema, name) {
			continue
		}
		if found.source != nil {
			b.fail(at, "FROM", "ambiguous_relation")
			return
		}
		found = viewRelation{source: o, schema: schema, name: name, alias: "T" + strconv.Itoa(len(b.relations)), sql: o.TargetName, nullable: left}
		if IsOceanBase(b.plan.Rules) {
			found.alias = quote(found.alias)
		}
		if stage, ok := b.names[id]; ok {
			found.sql = quote(stage)
		}
	}
	if found.source == nil {
		b.fail(at, "FROM", "unbound_relation")
		return
	}
	if r.Alias != nil {
		found.schema, found.name = "", r.Alias.Text
	}
	for _, other := range b.relations {
		if b.same(other.name, found.name) && (other.schema == "" || found.schema == "" || b.same(other.schema, found.schema)) {
			b.fail(at, "FROM", "duplicate_alias")
			return
		}
	}
	used[found.source.StableID] = true
	b.relations = append(b.relations, found)
}

func (b *viewBinder) bind(e *sqlsyntax.Expr, depth int) {
	if e == nil || b.failure != nil {
		return
	}
	if depth > 128 {
		b.fail(e.Span, e.Kind, "expression_depth")
		return
	}
	if e.Kind != "column" && e.Kind != "star" {
		for _, a := range e.Args {
			if e.Kind == "aggregate" && a.Kind == "star" {
				continue
			}
			b.bind(a, depth+1)
		}
		return
	}
	names := e.Name
	star := e.Kind == "star"
	if !star {
		names = names[:len(names)-1]
	}
	matched := 0
	for _, r := range b.relations {
		if !b.matches(names, r.schema, r.name) {
			continue
		}
		matched++
		for i, col := range r.source.Columns {
			physical := r.source.Names.Columns[i].Name
			name := col.Name
			if b.manual {
				name = physical
			}
			if !star && !b.same(e.Name[len(e.Name)-1].Text, name) {
				continue
			}
			col.Nullable = col.Nullable || r.nullable
			b.fields[e] = append(b.fields[e], viewField{name, r.alias + "." + quote(physical), col})
			if len(b.fields[e]) > len(b.output.Columns) {
				b.fail(e.Span, e.Kind, "projection_width")
				return
			}
		}
	}
	if len(b.fields[e]) == 0 {
		b.fail(e.Span, e.Kind, "unbound_column")
	} else if !star && len(b.fields[e]) != 1 || star && len(names) > 0 && matched != 1 {
		b.fail(e.Span, e.Kind, "ambiguous_column")
	}
}

func (b *viewBinder) compile(q *sqlsyntax.Query) string {
	if !b.matches(q.Name, b.output.Schema, b.output.Name) {
		b.fail(q.Name[0].Span, "VIEW", "header_identity")
		return ""
	}
	used := map[string]bool{}
	b.fields = map[*sqlsyntax.Expr][]viewField{}
	if q.From != nil {
		b.relation(*q.From, false, used)
		for _, j := range q.Joins {
			b.relation(j.Right, j.Kind == "LEFT", used)
			b.bind(j.On, 0)
		}
	}
	b.calls = map[*sqlsyntax.Expr]string{}
	for _, e := range q.Calls() {
		u, ok := b.contract.function(b.output, 0, e.Name[0].Text, e.Name[1].Text, len(e.Args))
		if !ok {
			b.fail(e.Span, "FUNCTION", "unbound_function")
			return ""
		}
		b.calls[e] = quote(b.namespace) + "." + quote(u.Name)
		used[u.StableID] = true
	}
	if len(used) != len(b.plan.Dependencies) {
		b.fail(sqlsyntax.Span{}, "FROM", "dependency_set")
	}
	for _, item := range q.Select {
		b.bind(item.Expr, 0)
	}
	b.bind(q.Where, 0)
	for _, e := range q.GroupBy {
		b.bind(e, 0)
	}
	if b.failure != nil {
		return ""
	}
	b.plan.Bound = true
	var projection, groups []string
	if len(q.Columns) > 0 && len(q.Columns) != len(b.output.Columns) {
		b.fail(q.Columns[0].Span, "VIEW", "header_width")
		return ""
	}
	for _, item := range q.Select {
		e := item.Expr
		if IsOceanBase(b.plan.Rules) && (e.Kind != "column" && e.Kind != "star" || len(q.GroupBy) > 0) {
			b.fail(e.Span, e.Kind, "projection_semantics")
			return ""
		}
		if e.Kind == "star" {
			for _, f := range b.fields[e] {
				if !b.outputColumn(q, e, len(projection), f.name, f.col) {
					return ""
				}
				projection = append(projection, f.sql)
			}
			continue
		}
		val := b.expr(e)
		name := ""
		if item.Alias != nil {
			name = item.Alias.Text
		} else if e.Kind == "column" {
			name = b.fields[e][0].name
		}
		if !b.outputColumn(q, e, len(projection), name, val.col) {
			return ""
		}
		if b.plan.Rules == SQLServerKingbaseRules && e.Kind != "column" && (varchar(val.col) || decimal(val.col)) {
			// Concatenation and decimal expressions can lose their type
			// modifier on KES. The binder has proved the exact output
			// width and scale, including both concatenation operands.
			typ := sqlKingbaseMapping(b.output.Columns[len(projection)]).Target
			val.sql = "CAST(" + val.sql + " AS " + typ + ")"
		}
		projection = append(projection, val.sql)
	}
	if len(projection) != len(b.output.Columns) {
		b.fail(q.Select[0].Expr.Span, "SELECT", "projection_width")
		return ""
	}
	if IsOceanBase(b.plan.Rules) {
		// The target publishes this query through a run-specific derived
		// table. Even a join that selects two IDs needs unique field names.
		for i := range projection {
			projection[i] += " AS " + quote(b.output.Names.Columns[i].Name)
		}
	}
	var out strings.Builder
	out.WriteString("SELECT " + strings.Join(projection, ", "))
	for i, r := range b.relations {
		if i == 0 {
			out.WriteString(" FROM ")
		} else {
			out.WriteString(" " + q.Joins[i-1].Kind + " JOIN ")
		}
		out.WriteString(r.sql + " " + r.alias)
		if i > 0 {
			out.WriteString(" ON " + b.condition(q.Joins[i-1].On))
		}
	}
	if q.Where != nil {
		out.WriteString(" WHERE " + b.condition(q.Where))
	}
	for _, e := range q.GroupBy {
		v := b.expr(e)
		if !exactNumber(v.col) {
			b.fail(e.Span, "GROUP BY", "group_semantics")
			return ""
		}
		groups = append(groups, v.sql)
	}
	if len(groups) > 0 {
		out.WriteString(" GROUP BY " + strings.Join(groups, ", "))
	}
	if out.Len() > 1<<20 {
		b.fail(sqlsyntax.Span{}, "VIEW", "statement_limit")
		return ""
	}
	return out.String()
}

func (b *viewBinder) outputColumn(q *sqlsyntax.Query, e *sqlsyntax.Expr, i int, name string, col catalog.Column) bool {
	if b.failure != nil {
		return false
	}
	if i >= len(b.output.Columns) {
		b.fail(e.Span, e.Kind, "projection_width")
		return false
	}
	want := b.output.Columns[i]
	if len(q.Columns) > 0 {
		name = q.Columns[i].Text
	}
	expectedName := want.Name
	if b.manual {
		expectedName = b.output.Names.Columns[i].Name
	}
	if !b.same(name, expectedName) {
		b.fail(e.Span, e.Kind, "projection_name")
		return false
	}
	if !sameViewType(col, want) || col.Nullable && !want.Nullable && e.Kind == "column" {
		b.fail(e.Span, e.Kind, "projection_contract")
		return false
	}
	return true
}

func viewType(c catalog.Column) bool {
	return c.Postgres != nil && slices.Contains([]string{"boolean", "text", "character varying", "uuid", "bytea", "time", "timestamp", "timestamptz", "json", "jsonb"}, c.Type) || exactNumber(c) || slices.Contains([]string{"bit", "date", "varchar", "nvarchar", "char", "nchar", "binary", "varbinary", "uniqueidentifier"}, c.Type)
}
