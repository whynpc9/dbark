package sqlsyntax_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

func ExampleParse() {
	tree, err := sqlsyntax.Parse(sqlsyntax.Source{ID: "v", Dialect: sqlsyntax.PostgreSQL, Kind: sqlsyntax.View,
		SQL: "SELECT c.id, count(*) AS n FROM customers c GROUP BY c.id"})
	if err != nil {
		panic(err)
	}
	col := tree.Query.Select[1]
	fmt.Println(col.Expr.Kind, col.Expr.Text, col.Expr.Args[0].Kind, col.Alias.Text)
	// Output: aggregate COUNT star n
}

func parse(t *testing.T, d sqlsyntax.Dialect, k sqlsyntax.Kind, sql string) *sqlsyntax.Tree {
	t.Helper()
	tree, err := sqlsyntax.Parse(sqlsyntax.Source{ID: "sample", Dialect: d, Kind: k, SQL: sql})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestViewTree(t *testing.T) {
	sql := "CREATE VIEW [dbo].[销]]售] ([编号], label, n) AS\n" +
		"SELECT o.id, CASE WHEN c.id IS NULL THEN N'未分配' ELSE c.name + N' O''Brien' END AS label, COUNT(*) n " +
		"FROM dbo.orders o LEFT OUTER JOIN dbo.customers AS c ON o.cid=c.id " +
		"WHERE NOT o.qty < 1 AND c.name IS NOT NULL OR o.id=42 GROUP BY o.id, c.id, c.name;"
	q := parse(t, sqlsyntax.SQLServer, sqlsyntax.View, sql).Query
	if len(q.Name) != 2 || !q.Name[1].Quoted || q.Name[1].Text != "销]售" || len(q.Columns) != 3 || q.Columns[0].Text != "编号" {
		t.Fatal("lost header identifier or view column order")
	}
	if len(q.Select) != 3 || q.Select[0].Expr.Name[1].Text != "id" || q.Select[1].Alias.Text != "label" || q.Select[2].Alias.Text != "n" {
		t.Fatal("lost column order or alias")
	}
	c := q.Select[1].Expr
	if c.Kind != "case" || c.Args[0].Kind != "when" || c.Args[0].Args[0].Text != "IS NULL" || c.Args[0].Args[1].Kind != "national_string" || c.Args[1].Kind != "else" {
		t.Fatal("lost CASE structure")
	}
	literal := c.Args[1].Args[0].Args[1]
	if literal.Text != " O'Brien" || sql[literal.Start:literal.End] != "N' O''Brien'" {
		t.Fatal("incorrect decoding or byte span")
	}
	if q.From.Name[0].Text != "dbo" || q.From.Alias.Text != "o" || len(q.Joins) != 1 || q.Joins[0].Kind != "LEFT" || q.Joins[0].Right.Alias.Text != "c" || q.Joins[0].On.Text != "=" {
		t.Fatal("lost join or relation")
	}
	assertShape(t, q.Where, "OR(AND(NOT(<(o.qty,1)),IS NOT NULL(c.name)),=(o.id,42))")
	assertShape(t, q.Select[2].Expr, "COUNT(*)")
	if len(q.GroupBy) != 3 {
		t.Fatal("incomplete GROUP BY")
	}
	assertShape(t, q.GroupBy[2], "c.name")
}

// Shape ignores source positions and identifier quoting for comparisons with
// catalog deparsers. It is only used for these synthetic test expressions.
func shape(e *sqlsyntax.Expr) string {
	var args []string
	for _, arg := range e.Args {
		args = append(args, shape(arg))
	}
	var name []string
	for _, part := range e.Name {
		name = append(name, part.Text)
	}
	if e.Kind == "star" {
		name = append(name, "*")
	}
	if len(name) > 0 {
		return strings.Join(name, ".")
	}
	if len(args) == 0 {
		return e.Text
	}
	op := e.Text
	if op == "" {
		op = e.Kind
	}
	return op + "(" + strings.Join(args, ",") + ")"
}

func assertShape(t *testing.T, e *sqlsyntax.Expr, want string) {
	t.Helper()
	if got := shape(e); got != want {
		t.Errorf("AST %s, want %s", got, want)
	}
}

func TestDialectPrecedence(t *testing.T) {
	for _, s := range corpus(t) {
		switch s.ID {
		case "sqlserver_precedence", "sqlserver_sign_test":
			assertShape(t, parse(t, s.Dialect, s.Kind, s.SQL).Expr, "-(*(qty,id))")
		case "postgresql_precedence", "postgresql_sign_test":
			assertShape(t, parse(t, s.Dialect, s.Kind, s.SQL).Expr, "*(-(qty),id)")
		}
	}
	for _, tt := range []struct {
		d         sqlsyntax.Dialect
		sql, want string
	}{
		{sqlsyntax.PostgreSQL, "a*-b*c", "*(*(a,-(b)),c)"},
		{sqlsyntax.SQLServer, "a*-b*c", "*(a,-(*(b,c)))"},
		{sqlsyntax.PostgreSQL, "a || b + c * -d::numeric(12,3)", "||(a,+(b,*(c,-(NUMERIC(12,3)(d)))))"},
		{sqlsyntax.SQLServer, "a - b - c / 2", "-(-(a,b),/(c,2))"},
		{sqlsyntax.PostgreSQL, "a % -b", "%(a,-(b))"},
		{sqlsyntax.PostgreSQL, "CASE x WHEN 1 THEN x WHEN 2 THEN y ELSE z END", "case(x,when(1,x),when(2,y),else(z))"},
	} {
		assertShape(t, parse(t, tt.d, sqlsyntax.Generated, tt.sql).Expr, tt.want)
	}
}

func TestSearchedCaseAggregateScope(t *testing.T) {
	const expr = "CASE WHEN SUM(qty) > 0 THEN SUM(qty) ELSE 0 END"
	for _, d := range []sqlsyntax.Dialect{sqlsyntax.SQLServer, sqlsyntax.PostgreSQL} {
		t.Run(string(d), func(t *testing.T) {
			q := parse(t, d, sqlsyntax.View, "SELECT "+expr+" FROM orders").Query
			assertShape(t, q.Select[0].Expr, "case(when(>(SUM(qty),0),SUM(qty)),else(0))")
			q = parse(t, d, sqlsyntax.View, "SELECT CASE WHEN NOT (COUNT(*) = 0) AND MAX(qty) IS NOT NULL THEN 1 ELSE 0 END FROM orders").Query
			assertShape(t, q.Select[0].Expr.Args[0].Args[0], "AND(NOT(=(COUNT(*),0)),IS NOT NULL(MAX(qty)))")

			for _, s := range []sqlsyntax.Source{
				{Kind: sqlsyntax.View, SQL: "SELECT SUM(" + expr + ") FROM orders"},
				{Kind: sqlsyntax.View, SQL: "SELECT id FROM orders WHERE " + expr + " > 0"},
				{Kind: sqlsyntax.View, SQL: "SELECT o.id FROM orders o JOIN customers c ON " + expr + " = c.id"},
				{Kind: sqlsyntax.View, SQL: "SELECT COUNT(*) FROM orders GROUP BY " + expr},
				{Kind: sqlsyntax.Default, SQL: expr},
				{Kind: sqlsyntax.Generated, SQL: expr},
				{Kind: sqlsyntax.Check, SQL: expr + " > 0"},
			} {
				s.Dialect = d
				tree, err := sqlsyntax.Parse(s)
				var r *sqlsyntax.Rejection
				if tree != nil || !errors.As(err, &r) || r.Reason != "aggregate_context" || r.Start != strings.Index(s.SQL, "SUM(qty)") {
					t.Errorf("expected rejection at inner aggregate in %q, got %v", s.SQL, err)
				}
			}
		})
	}
}

func TestPostgreSQLBooleanOperands(t *testing.T) {
	q := parse(t, sqlsyntax.PostgreSQL, sqlsyntax.View,
		"SELECT (qty > 0)::int, CAST(qty > 0 AS int), (qty > 0) = TRUE, (qty IS NULL OR qty < 0)::integer FROM orders").Query
	assertShape(t, q.Select[0].Expr, "INT(>(qty,0))")
	assertShape(t, q.Select[1].Expr, "INT(>(qty,0))")
	assertShape(t, q.Select[2].Expr, "=(>(qty,0),TRUE)")
	assertShape(t, q.Select[3].Expr, "INTEGER(OR(IS NULL(qty),<(qty,0)))")
	assertShape(t, parse(t, sqlsyntax.PostgreSQL, sqlsyntax.Generated, "(qty > 0)::int + 1").Expr, "+(INT(>(qty,0)),1)")
}

func TestLiteralsStarsAndDefaults(t *testing.T) {
	const n = "123456789012345678901234567890.12345678"
	q := parse(t, sqlsyntax.PostgreSQL, sqlsyntax.View, "SELECT t.*, "+n+" AS n, '' AS s, NULL AS a FROM \"业务\".\"a\"\"b\" t").Query
	assertShape(t, q.Select[0].Expr, "t.*")
	if q.From.Name[1].Text != "a\"b" || q.Select[1].Expr.Text != n || q.Select[2].Expr.Kind != "string" || q.Select[2].Expr.Text != "" || q.Select[3].Expr.Kind != "null" {
		t.Fatal("quoted identifier, numeric text, empty string or null changed")
	}
	seq := parse(t, sqlsyntax.PostgreSQL, sqlsyntax.Default, "nextval('public.ids'::regclass)").Expr
	if seq.Kind != "sequence" || seq.Args[0].Text != "public.ids" {
		t.Fatal("lost PG sequence reference")
	}
	seq = parse(t, sqlsyntax.SQLServer, sqlsyntax.Default, "NEXT VALUE FOR dbo.[Ids]").Expr
	if seq.Kind != "sequence" || !seq.Name[1].Quoted || seq.Name[1].Text != "Ids" {
		t.Fatal("lost T-SQL sequence reference")
	}
}

func TestRejectionIsLocatedAndRedacted(t *testing.T) {
	const sql = "SELECT 'private value',\r\n  \"姓名\", app.secret_udf(1) FROM t"
	tree, err := sqlsyntax.Parse(sqlsyntax.Source{ID: "sensitive_id", Dialect: sqlsyntax.PostgreSQL, Kind: sqlsyntax.View, SQL: sql})
	var r *sqlsyntax.Rejection
	if tree != nil || !errors.As(err, &r) || r.ID != "sensitive_id" || r.Reason != "function" || r.Line != 2 || r.Column != 9 || sql[r.Start:r.End] != "app.secret_udf" {
		t.Fatalf("bad rejection: %v", err)
	}
	if err.Error() != "view_subset_v1: function at 2:9" {
		t.Fatal("unexpected or sensitive diagnostic")
	}
}

func TestFailClosed(t *testing.T) {
	for _, tt := range []struct{ sql, reason string }{
		{"SELECT 1 /* nested /* comment */", "unterminated_comment"},
		{"SELECT 'secret", "unterminated_quote"},
		{"SELECT \"unterminated", "unterminated_quote"},
		{"SELECT \"\"", "empty_identifier"},
		{"SELECT 1; /* gap */ SELECT 2", "multiple_statements"},
		{"SELECT 1 INTO t", "unexpected_token"},
		{"SELECT t.* + 1 FROM t", "star_context"},
		{"SELECT *", "star_without_source"},
		{"SELECT id FROM (SELECT 1 AS id) x", "subquery"},
		{"SELECT id FROM t WHERE SUM(qty)>2", "aggregate_context"},
		{"SELECT COUNT(DISTINCT x) FROM t", "set_quantifier"},
		{"SELECT \"sum\"(qty) FROM t", "function"},
		{"SELECT ſum(qty) FROM t", "function"},
		{"SELECT 1.2e30", "number"},
		{"SELECT a=b=c FROM t", "chained_predicate"},
		{"SELECT (a)=b=c FROM t", "chained_predicate"},
		{"SELECT (a=b)=true=false FROM t", "chained_predicate"},
		{"SELECT (a=b)::int=1=2 FROM t", "chained_predicate"},
		{"SELECT CAST(x AS numeric(2,3)) FROM t", "cast_modifier"},
		{"SELECT 1;\x00SELECT 2", "encoding"},
		{"SELECT 1 -- \xff", "encoding"},
		{strings.Repeat(" ", 1<<20) + "x", "byte_limit"},
		{"SELECT " + strings.Repeat("(", 65) + "1" + strings.Repeat(")", 65), "depth_limit"},
		{"SELECT " + strings.Repeat("1,", 2100) + "1", "token_limit"},
	} {
		tree, err := sqlsyntax.Parse(sqlsyntax.Source{Dialect: sqlsyntax.PostgreSQL, Kind: sqlsyntax.View, SQL: tt.sql})
		var r *sqlsyntax.Rejection
		if tree != nil || !errors.As(err, &r) || r.Reason != tt.reason {
			t.Errorf("expected %s for %.50q, got %v", tt.reason, tt.sql, err)
		}
	}
	for _, s := range []sqlsyntax.Source{
		{Dialect: "mysql", Kind: sqlsyntax.View, SQL: "SELECT 1"},
		{Dialect: sqlsyntax.PostgreSQL, Kind: "materialized_view", SQL: "SELECT 1"},
		{Dialect: sqlsyntax.SQLServer, Kind: "indexed_view", SQL: "SELECT 1"},
		{Dialect: sqlsyntax.SQLServer, Kind: sqlsyntax.Check, SQL: "1"},
		{Dialect: sqlsyntax.SQLServer, Kind: sqlsyntax.View, SQL: "SELECT CASE WHEN SUM(qty) THEN 1 ELSE 0 END FROM orders"},
		{Dialect: sqlsyntax.SQLServer, Kind: sqlsyntax.View, SQL: "SELECT id FROM orders WHERE (qty > 0) = 1"},
		{Dialect: sqlsyntax.SQLServer, Kind: sqlsyntax.View, SQL: "SELECT (qty > 0)::int FROM orders"},
		{Dialect: sqlsyntax.SQLServer, Kind: sqlsyntax.Generated, SQL: "[x]::int"},
		{Dialect: sqlsyntax.SQLServer, Kind: sqlsyntax.View, SQL: "SELECT * FROM db..t"},
		{Dialect: sqlsyntax.SQLServer, Kind: sqlsyntax.Default, SQL: "[dbo].[newid]()"},
		{Dialect: sqlsyntax.PostgreSQL, Kind: sqlsyntax.Default, SQL: "nextval('a.b.s'::regclass)"},
		{Dialect: sqlsyntax.PostgreSQL, Kind: sqlsyntax.Generated, SQL: "(SELECT 1)"},
	} {
		if tree, err := sqlsyntax.Parse(s); tree != nil || err == nil {
			t.Errorf("should reject %q", s.SQL)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range corpus(f) {
		f.Add(s.SQL)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		if len(sql) > 8192 {
			t.Skip()
		}
		for _, d := range []sqlsyntax.Dialect{sqlsyntax.SQLServer, sqlsyntax.PostgreSQL} {
			for _, k := range []sqlsyntax.Kind{sqlsyntax.View, sqlsyntax.Default, sqlsyntax.Check, sqlsyntax.Generated} {
				src := sqlsyntax.Source{Dialect: d, Kind: k, SQL: sql}
				tree, err := sqlsyntax.Parse(src)
				if k == sqlsyntax.View {
					v := sqlsyntax.FreezeView(src)
					if f := v.Failure; f != nil {
						if len(v.Tokens) != 0 || f.Start < 0 || f.End < f.Start || f.End > len(sql) || f.Line < 1 || f.Column < 1 {
							t.Fatal("invalid frozen rejection")
						}
					} else if err != nil || !reflect.DeepEqual(tree.Query, v.Query(d)) {
						t.Fatal("frozen view changed the parse tree")
					}
				}
				if err != nil {
					var r *sqlsyntax.Rejection
					if tree != nil || !errors.As(err, &r) || r.Start < 0 || r.End < r.Start || r.End > len(sql) || r.Line < 1 || r.Column < 1 {
						t.Fatal("invalid rejection")
					}
					continue
				}
				again, err := sqlsyntax.Parse(src)
				if err != nil || tree == nil || !reflect.DeepEqual(tree, again) {
					t.Fatal("non-deterministic parse")
				}
				src.SQL += "\n; SELECT 1"
				if tree, err := sqlsyntax.Parse(src); tree != nil || err == nil {
					t.Fatal("accepted a second statement")
				}
			}
		}
	})
}
