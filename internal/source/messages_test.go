package source_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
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

func TestSQLServerViewMessages(t *testing.T) {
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
		sql   string
		count int
		fail  bool
	}{
		{"SELECT 1", 1, false},
		{"SELECT 1 WHERE 1=0", 0, false},
		{"SELECT SUM(n) FROM (VALUES(1),(NULL)) AS t(n)", 1, false},
		{"SELECT n FROM (VALUES(1),(2),(3)) AS t(n)", 3, false},
		{"RAISERROR ('NEVER_LOG', 10, 1); SELECT 1", 0, true},
		{"SELECT 1; RAISERROR ('NEVER_LOG', 10, 1)", 0, true},
		{"SELECT 1; SELECT 2", 0, true},
		{"SELECT 1/0", 0, true},
		{"SELECT * FROM intentionally_missing_view", 0, true},
		{"SELECT 1", 1, false},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		rows, err := source.ViewRows(ctx, conn, tc.sql)
		count := 0
		if err == nil {
			for rows.Next() {
				var n int
				if err = rows.Scan(&n); err != nil {
					break
				}
				count++
			}
			err = errors.Join(err, rows.Err(), rows.Close())
		}
		if ctx.Err() != nil || tc.fail != (err != nil) || !tc.fail && tc.count != count {
			t.Errorf("%s: %v rows=%d timeout=%v", tc.sql, err, count, ctx.Err())
		}
		cancel()
	}
	t.Run("lost first response", func(t *testing.T) {
		proxy, err := faultproxy.Start(t.Context(), db.Address)
		if err != nil {
			t.Fatal(err)
		}
		defer proxy.Close()
		via := db
		via.Address = proxy.Address()
		pool, err := source.Open(source.SQLServer, via.DSN("sa", via.Password), via.CAFile)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		conn, err := pool.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := proxy.Arm(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		rows, err := source.ViewRows(ctx, conn, "SELECT 1")
		if err == nil {
			if rows.Next() {
				t.Fatal("read a row after lost reply")
			}
			err = errors.Join(rows.Err(), rows.Close())
		}
		if !proxy.Dropped() || err == nil || ctx.Err() != nil {
			t.Errorf("lost reply: dropped=%v err=%v timeout=%v", proxy.Dropped(), err, ctx.Err())
		}
	})
}
