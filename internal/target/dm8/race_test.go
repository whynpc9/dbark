//go:build dm8 && race

package dm8

import (
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/testkit"
)

// The CLI fixture tests a real CGO-disabled binary. Also exercise the
// driver in this instrumented process, particularly cancel vs statement close.
func TestLiveDriverUnderRaceDetector(t *testing.T) {
	db := testkit.StartDM8(t)
	dsn, root := db.Gateway(t)
	r, ok, err := Run(t.Context(), dsn, root, 65536)
	if err != nil || ok {
		t.Fatal("expected blocked CGO-enabled test build", err)
	}
	for _, key := range []string{"tls_verify", "cleanup", "commit_reconciliation", "bulk_commit_reconciliation", "claim_wait_commit", "claim_wait_rollback", "cancel_semantics", "query_timeout", "deadlock_rollback"} {
		if r.Profile.Capabilities[key].State != profile.Supported {
			t.Errorf("%s: %s", key, r.Evidence.Observations[key])
		}
	}

	// Releasing a guard by mistake must stop this controller, even when
	// nobody else is waiting to take the lock.
	e, err := parse(db.URL(), "")
	if err != nil {
		t.Fatal(err)
	}
	pool := e.pool()
	defer pool.Close()
	ctx := t.Context()
	c, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal("test connection failed")
	}
	defer c.Close()
	s, err := inspect(ctx, c, e.user)
	if err != nil {
		t.Fatal("test session rejected")
	}
	f := sessions{db: pool, endpoint: e, base: s, control: c}
	if f.guard(ctx) != nil || unlock(ctx, c, 2*s.schema) != nil {
		t.Fatal("guard setup failed")
	}
	for i := 0; i < 2; i++ {
		if _, _, err = f.pin(ctx, pool); err != errGuard {
			t.Fatal("continued after loss of the namespace lock")
		}
	}
}
