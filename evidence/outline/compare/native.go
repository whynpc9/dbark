//go:build native

package main

import (
	pg "github.com/pganalyze/pg_query_go/v6"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

func init() {
	candidates = append(candidates, candidate{"pg_query_go", sqlsyntax.PostgreSQL, func(in input) (counts, error) {
		return jsonPG(in, pg.ParseToJSON, pg.ParsePlPgSqlToJSON)
	}})
}
