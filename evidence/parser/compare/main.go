// This isolated experiment counts parser acceptance, not migration support.
// It only reads the checked-in synthetic corpus. It never executes SQL.
package main

import (
	"encoding/csv"
	"encoding/json"
	"log"
	"os"

	tsql "github.com/bytebase/omni/mssql/parser"
	pg "github.com/bytebase/omni/pg/parser"
	h "github.com/ha1tch/tsqlparser"
	wasm "github.com/wasilibs/go-pgquery"
)

type sample struct{ ID, Dialect, Kind, SQL, Result string }

// Use a statement context for candidates without a standalone expression API.
func (s sample) statement() string {
	switch s.Kind {
	case "view":
		return s.SQL
	case "check":
		return "SELECT 1 WHERE " + s.SQL
	case "default", "generated":
		return "SELECT " + s.SQL
	}
	panic(s.Kind)
}

func outcome(n int, failed bool) string {
	if failed || n == 0 {
		return "error"
	}
	if n > 1 {
		return "multiple"
	}
	return "parsed"
}

var native func(string) string

func main() {
	data, err := os.ReadFile("../../../internal/sqlsyntax/testdata/corpus.json")
	if err != nil {
		log.Fatal(err)
	}
	var samples []sample
	if err = json.Unmarshal(data, &samples); err != nil {
		log.Fatal(err)
	}
	w := csv.NewWriter(os.Stdout)
	w.Write([]string{"id", "dialect", "kind", "expected", "omni", "tsqlparser", "go-pgquery", "pg_query_go"})
	for _, s := range samples {
		sql := s.statement()
		row := []string{s.ID, s.Dialect, s.Kind, s.Result, "-", "-", "-", "-"}
		switch s.Dialect {
		case "sqlserver":
			a, e := tsql.Parse(sql)
			row[4] = outcome(a.Len(), e != nil)
			b, errs := h.Parse(sql)
			row[5] = outcome(len(b.Statements), len(errs) > 0)
		case "postgresql":
			a, e := pg.ParseRelease(sql, 17)
			row[4] = outcome(a.Len(), e != nil)
			b, e := wasm.Parse(sql)
			row[6] = outcome(len(b.GetStmts()), e != nil)
			if native != nil {
				row[7] = native(sql)
			}
		default:
			log.Fatal(s.Dialect)
		}
		w.Write(row)
	}
	w.Flush()
	if err = w.Error(); err != nil {
		log.Fatal(err)
	}
}
