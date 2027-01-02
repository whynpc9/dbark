//go:build dm8 && race

package dm8

import (
	"testing"

	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/testkit"
)

// The CLI fixture tests a real CGO-disabled binary. Also exercise the
// driver in this instrumented process, particularly cancel vs statement close.
func TestLiveDriverUnderRaceDetector(t *testing.T) {
	db := testkit.StartDM8(t)
	db.PreparePrograms(t)
	dsn, root := db.Gateway(t)
	sandbox, business := db.ProgramURLs(dsn)
	r, ok, err := Run(t.Context(), target.Options{DSN: dsn, Sandbox: sandbox, Business: business, CAFile: root, ValueBytes: 65536})
	if err != nil || ok {
		t.Fatal("expected blocked CGO-enabled test build", err)
	}
	for _, key := range []string{"tls_verify", "cleanup", "commit_reconciliation", "bulk_commit_reconciliation", "claim_wait_commit", "claim_wait_rollback",
		"cancel_semantics", "query_timeout", "deadlock_rollback", "prog_sandbox_isolation", "prog_object_status", "identity_explicit_insert", "sequence_reseed"} {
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
	if f.guard(ctx) != nil {
		t.Fatal("guard setup failed")
	}
	t.Run("identity_session", func(t *testing.T) { checkIdentitySession(t, &f) })
	if unlock(ctx, c, 2*s.schema) != nil {
		t.Fatal("could not release test lock")
	}
	for i := 0; i < 2; i++ {
		if _, _, err = f.pin(ctx, pool); err != errGuard {
			t.Fatal("continued after loss of the namespace lock")
		}
	}
}

func checkIdentitySession(t *testing.T, f *sessions) {
	ctx := t.Context()
	if _, err := f.control.ExecContext(ctx, "CREATE TABLE DBK_SESSION_ID (ID INT IDENTITY(10,1) PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	defer f.control.ExecContext(ctx, "DROP TABLE DBK_SESSION_ID")
	// Deliberately recycle one worker session. A fresh connection would
	// mask a missing OFF in either of the real transaction exit paths.
	pool := f.endpoint.pool()
	defer pool.Close()
	pool.SetMaxIdleConns(1)
	pool.SetMaxOpenConns(1)
	store := chunkStore{migration: &migration{sessions: f}, work: load.Work{Entry: plan.Entry{
		TargetName: "DBK_SESSION_ID", Counter: &plan.Counter{Kind: "identity", Column: 1}}}}
	for i := range 2 {
		tx, err := store.begin(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		var before, after int64
		if err := tx.tx.QueryRowContext(ctx, "SELECT SESSID() FROM DUAL").Scan(&before); err != nil {
			t.Fatal(err)
		}
		const insert = "INSERT INTO DBK_SESSION_ID (ID) VALUES (?)"
		if _, err := tx.tx.ExecContext(ctx, insert, i); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRowContext(ctx, "SELECT SESSID() FROM DUAL").Scan(&after); err != nil || before != after {
			t.Fatal("did not recycle the tested worker", err)
		}
		if _, err := pool.ExecContext(ctx, insert, 5); code(err) != -2723 {
			t.Fatal("explicit identity inserts still enabled on returned connection", err)
		}
	}
}
