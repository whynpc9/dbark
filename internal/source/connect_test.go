package source_test

import (
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/source"
)

func TestRejectInsecureSourceURLs(t *testing.T) {
	const pg = "postgresql://u:DO_NOT_LOG@localhost/test"
	const ms = "sqlserver://u:DO_NOT_LOG@localhost?database=test"
	for _, tc := range []struct{ kind, dsn string }{
		{source.Postgres, pg + "?sslmode=disable"},
		{source.Postgres, pg + "?sslmode=prefer"},
		{source.Postgres, pg + "?sslmode=verify-full&sslmode=disable"},
		{source.Postgres, pg + "?service=other"},
		{source.Postgres, pg + "?options=-csearch_path=public"},
		{source.Postgres, "postgresql://u:DO_NOT_LOG@one,two/test"},
		{source.Postgres, "postgresql://localhost/test"},
		{source.Postgres, ms},
		{source.SQLServer, ms + "&TrustServerCertificate=true"},
		{source.SQLServer, ms + "&encrypt=disable"},
		{source.SQLServer, ms + "&log=255"},
		{source.SQLServer, ms + "&change+password=x"},
		{source.SQLServer, ms + "&database=other"},
		{source.SQLServer, pg},
		{source.SQLServer, "sqlserver://u:DO_NOT_LOG@localhost"},
	} {
		db, err := source.Open(tc.kind, tc.dsn, "")
		if db != nil {
			db.Close()
		}
		if err == nil || strings.Contains(err.Error(), "DO_NOT_LOG") {
			t.Fatal("expected a sanitized rejection")
		}
	}
}
