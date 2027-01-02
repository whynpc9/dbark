package sqlsyntax_test

import (
	"reflect"
	"testing"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

func TestPrerequisiteGrammarIsOptIn(t *testing.T) {
	src := sqlsyntax.Source{Dialect: sqlsyntax.SQLServer, Kind: sqlsyntax.View,
		SQL: `CREATE VIEW dbo.v AS SELECT [dbo].[f]]x](dbo.g(), a.id) AS i
		FROM dbo.t a JOIN dbo.t b ON dbo.equal_id(b.id)=a.id
		WHERE dbo.positive(a.id)>0 GROUP BY dbo.group_id(a.id)`}
	if _, err := sqlsyntax.Parse(src); err == nil || sqlsyntax.FreezeView(src).Failure == nil {
		t.Fatal("ordinary grammar or override accepted a user-defined function")
	}
	v := sqlsyntax.FreezeViewCalls(src)
	q := v.Query(sqlsyntax.SQLServer)
	if v.Grammar != sqlsyntax.CallGrammar || q == nil || v.Query(sqlsyntax.PostgreSQL) != nil {
		t.Fatal("wrong dialect or grammar", v.Failure)
	}
	var got []string
	for _, call := range q.Calls() {
		got = append(got, call.Name[0].Text+"."+call.Name[1].Text)
	}
	if !reflect.DeepEqual(got, []string{"dbo.f]x", "dbo.g", "dbo.equal_id", "dbo.positive", "dbo.group_id"}) {
		t.Fatal("missed call site", got)
	}
	v.Grammar = sqlsyntax.Grammar
	if v.Query(sqlsyntax.SQLServer) != nil {
		t.Fatal("downgraded call tokens accepted")
	}
	src.SQL = "CREATE VIEW compat.v AS SELECT compat.fn(id)+compat.other(id) AS i FROM compat.items"
	if q := sqlsyntax.FreezeViewCalls(src).Query(sqlsyntax.SQLServer); q == nil || len(q.Calls()) != 2 {
		t.Fatal("multiple siblings in a single expression were not preserved")
	}
	src.SQL = "CREATE VIEW dbo.v AS SELECT id FROM dbo.t /* dbo.ignored(id) */"
	if !reflect.DeepEqual(sqlsyntax.FreezeViewCalls(src), sqlsyntax.FreezeView(src)) {
		t.Fatal("ordinary view changed")
	}
	for _, x := range []string{"f(i)", "other.dbo.f(i)", "server.db.dbo.f(i)", "dbo.f(*)", "dbo.f(i,)", "dbo.f(i); DROP TABLE t", "dbo.f((SELECT 1))"} {
		src.SQL = "CREATE VIEW dbo.v AS SELECT " + x + " AS i FROM dbo.t"
		if sqlsyntax.FreezeViewCalls(src).Failure == nil {
			t.Fatal("accepted unsupported call", x)
		}
	}
	for _, sql := range []string{"CREATE VIEW dbo.v AS SELECT dbo.f(i) AS i FROM dbo.t ORDER BY i", "CREATE VIEW dbo.v AS SELECT dbo.f(i), 'private' FROM dbo.t"} {
		src.SQL = sql
		if x, y := sqlsyntax.FreezeViewCalls(src), sqlsyntax.FreezeView(src); x.Failure == nil || !reflect.DeepEqual(x, y) {
			t.Fatal("new rejection cannot be replayed by the v5 reader")
		}
	}
	src.Dialect, src.SQL = sqlsyntax.PostgreSQL, "CREATE VIEW public.v AS SELECT public.f(i) AS i FROM public.t"
	if sqlsyntax.FreezeViewCalls(src).Failure == nil {
		t.Fatal("changed PostgreSQL grammar")
	}
}
