package sqlsyntax

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestViewTokensPreserveSourcePositionsWithoutCommentsOrLiterals(t *testing.T) {
	src := Source{ID: "id", Dialect: SQLServer, Kind: View, SQL: "CREATE VIEW dbo.v AS\r\nSELECT /*隐私*/ [n] + 1 AS x FROM dbo.t"}
	v := FreezeView(src)
	q := v.Query(src.Dialect)
	if q == nil || len(q.Select) != 1 {
		t.Fatalf("cannot rebuild view: %+v", v)
	}
	at := q.Select[0].Expr.Args[0].Span
	f := v.Problem(at, "column", "missing")
	if f.Line != 2 || f.Column != 15 || f.Start != strings.Index(src.SQL, "[n]") || f.End-f.Start != 3 {
		t.Fatal(f)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "隐私") {
		t.Fatal("comment retained")
	}
	for _, sql := range []string{"SELECT 'NEVER_COPY_VIEW' AS x", "WITH x AS (SELECT 'NEVER_COPY_VIEW' AS x) SELECT x FROM x", "SELECT id FROM t; DROP TABLE NEVER_COPY_VIEW"} {
		src.SQL = sql
		v = FreezeView(src)
		b, _ = json.Marshal(v)
		if v.Failure == nil || v.Query(src.Dialect) != nil || len(v.Tokens) > 0 || strings.Contains(string(b), "NEVER_COPY_VIEW") {
			t.Fatal(string(b))
		}
	}
}

func TestDynamicSourceInsideRejectedView(t *testing.T) {
	v := FreezeView(Source{Dialect: SQLServer, SQL: "WITH source_cte AS (\nSELECT * FROM OPENQUERY(server, 'NEVER_LOG')) SELECT * FROM source_cte"})
	if v.Failure == nil || v.Failure.Construct != "OPENQUERY" || v.Failure.Reason != "dynamic_source" || v.Failure.Line != 2 || len(v.Tokens) != 0 {
		t.Fatal(v)
	}
}
