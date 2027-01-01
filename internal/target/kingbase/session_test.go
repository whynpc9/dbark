//go:build kingbasees

package kingbase

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestPostgresKingbaseStatementTimeout(t *testing.T) {
	d := testkit.StartSQLTarget(t, "kingbasees")
	e, err := parse(d.URL(), "dbark_probe", d.CAFile)
	if err != nil {
		t.Fatal("invalid fixture endpoint")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	// Leave enough time for a real read beyond the probe's timeout. A
	// migration must not silently disable a DBA's finite limit either.
	d.Admin(t, "ALTER ROLE dbark_probe SET statement_timeout='30s';")
	s, err := e.pin(ctx, "KingbaseES V009R002C012")
	if err != nil {
		t.Fatal("could not initialize migration connection")
	}
	defer s.Close()
	var limit string
	if err := s.QueryRowContext(ctx, "SELECT current_setting('statement_timeout') FROM pg_sleep(13)").Scan(&limit); err != nil || limit != "30s" {
		t.Fatal("migration read did not honor the role's statement timeout")
	}
}

func TestEndpointBindsSingleServerAndNamespace(t *testing.T) {
	const namespace = "migration_target"
	const good = "kingbase://migration_target:p%27%5C%40@server.local:54321/sales"
	e, err := parse(good, namespace, "")
	if err != nil || e.address != "server.local:54321" || e.database != "sales" || e.user != namespace || e.password != "p'\\@" {
		t.Fatal("failed to bind explicit endpoint")
	}
	for _, bad := range []string{
		"postgresql://migration_target:p@server.local:54321/sales",
		"kingbase://migration_target:p@server.local/sales",
		"kingbase://migration_target:p@host1,host2:54321/sales",
		"kingbase://migration_target:p@server.local:0/sales",
		"kingbase://migration_target:p@server.local:54321/sales/test",
		"kingbase://migration_target:p@server.local:54321/sales%2Ftest",
		"kingbase://migration_target:p@server.local:54321/",
		"kingbase://migration_target@server.local:54321/sales",
		"kingbase://other:p@server.local:54321/sales",
		"kingbase://server.local:54321/sales",
		good + "?sslmode=disable", good + "?options=x", good + "#host",
	} {
		if _, err := parse(bad, namespace, ""); !errors.Is(err, target.ErrDSN) {
			t.Fatal("accepted an invalid endpoint")
		}
	}
	if _, err := parse(good, namespace, t.TempDir()+"/missing.pem"); !errors.Is(err, target.ErrDSN) {
		t.Fatal("accepted a missing CA")
	}
}

// The independent lock watcher and all chunk workers may check the same
// controller at once. Exercise a pinned Gokb connection, not a pool.
func TestPostgresKingbaseConcurrentChecks(t *testing.T) {
	d := testkit.StartSQLTarget(t, "kingbasees")
	e, err := parse(d.URL(), "dbark_probe", d.CAFile)
	if err != nil {
		t.Fatal("invalid fixture endpoint")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	s, err := e.pin(ctx, "KingbaseES V009R002C012")
	if err != nil {
		t.Fatal("could not pin controller")
	}
	defer s.Close()
	for _, key := range []int{1, 2} {
		var ok bool
		if err := s.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1::int,$2::int)", s.scope, key).Scan(&ok); err != nil || !ok {
			t.Fatal("cannot claim fixture control locks")
		}
	}
	m := &migration{control: s}
	if err := m.Check(ctx); err != nil {
		t.Fatal("initial controller check failed")
	}
	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			for range 200 {
				if err := m.Check(ctx); err != nil {
					t.Error("concurrent check lost the controller")
					return
				}
			}
		})
	}
	workers.Wait()
	stopped, stop := context.WithCancel(ctx)
	stop()
	if !errors.Is(m.Check(stopped), context.Canceled) || m.Check(ctx) != nil {
		t.Fatal("cancelled caller invalidated a healthy controller")
	}
	if _, err := s.ExecContext(ctx, "SELECT pg_advisory_unlock($1::int,1)", s.scope); err != nil {
		t.Fatal("unlock failed")
	}
	if m.Check(ctx) == nil {
		t.Fatal("missed a real controller lock loss")
	}
}
