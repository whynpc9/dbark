//go:build native

package main

import pg "github.com/pganalyze/pg_query_go/v6"

func init() {
	native = func(sql string) string {
		result, err := pg.Parse(sql)
		return outcome(len(result.GetStmts()), err != nil)
	}
}
