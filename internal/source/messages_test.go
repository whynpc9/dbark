package source_test

import (
	"errors"
	"testing"

	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestSQLServerNotices(t *testing.T) {
	db := testkit.StartDatabase(t, "sqlserver")
	pool, err := source.Open(source.SQLServer, db.DSN("sa", db.Password), db.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	conn, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, tc := range []struct {
		query   string
		warning bool
	}{
		{"SELECT 1", false},
		{"RAISERROR ('NEVER_LOG', 10, 1); SELECT 1", true},
		{"SELECT 1; RAISERROR ('NEVER_LOG', 10, 1)", true},
		{"SELECT SUM(n) FROM (VALUES(1),(NULL)) AS t(n)", true},
		{"SELECT 1", false},
	} {
		ctx, check := source.CheckMessages(t.Context())
		var n int
		if err := conn.QueryRowContext(ctx, tc.query).Scan(&n); err != nil || n != 1 {
			t.Fatal("expected a successful statement")
		}
		if errors.Is(check(), source.ErrWarning) != tc.warning {
			t.Fatal("notice missed or attributed to another query")
		}
	}
}
