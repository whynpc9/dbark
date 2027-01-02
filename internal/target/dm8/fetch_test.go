//go:build dm8

package dm8

import (
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

// The first response holds 100 rows. A result that ends exactly there needs
// one more fetch, which has nothing left to return.
func TestLiveFetchBoundary(t *testing.T) {
	db := testkit.StartDM8(t)
	dsn, root := db.Gateway(t)
	e, err := parse(dsn, root)
	if err != nil {
		t.Fatal(err)
	}
	pool := e.pool()
	defer pool.Close()
	c, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal("test connection failed")
	}
	defer c.Close()
	// Reuse one session. A refused response would close it.
	for _, width := range []int{1, 450, 7000} {
		for _, want := range []int{0, 1, 99, 100, 101, 199, 200, 201, 300, 1000} {
			rows, err := c.QueryContext(t.Context(), "SELECT LEVEL,RPAD('x',?,'y') FROM DUAL WHERE ?>0 CONNECT BY LEVEL<=?", width, want, want)
			if err != nil {
				t.Fatal(width, want, err)
			}
			got := 0
			for rows.Next() {
				var n int
				var text string
				if err := rows.Scan(&n, &text); err != nil || n != got+1 || len(text) != width {
					t.Fatal("wrong row", width, want, n, err)
				}
				got++
			}
			if err := rows.Err(); err != nil || got != want {
				t.Fatal("incomplete result", width, want, got, err)
			}
			if err := rows.Close(); err != nil {
				t.Fatal(width, want, err)
			}
			if err := c.PingContext(t.Context()); err != nil {
				t.Fatal("session lost after a complete result", width, want, err)
			}
		}
	}
}
