//go:build race && kingbasees && oceanbase

package sqlprobe

import (
	"errors"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Test the in-process drivers under instrumentation in addition to running
// the deployable, CGO-disabled CLI in its own process.
func TestLiveSQLRace(t *testing.T) {
	for _, tc := range []struct {
		kind, scheme string
		run          target.Probe
	}{
		{"kingbasees", "kingbase", Kingbase}, {"oceanbase_mysql", "oceanbase", OceanBase},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			d := testkit.StartSQLTarget(t, tc.kind)
			ctx := t.Context()
			d.PreparePrograms(t)
			sandboxURL, businessURL := d.ProgramURLs()
			r, ok, err := tc.run(ctx, target.Options{DSN: d.URL(), Sandbox: sandboxURL, Business: businessURL, CAFile: d.CAFile, ValueBytes: 64 << 10})
			if ok || err != nil {
				t.Fatal("instrumented CGO build cannot be marked ready", err)
			}
			for _, k := range append([]string{"prog_sandbox_isolation"}, required...) {
				if k == "cgo_disabled" || k == "transactional_ddl" {
					continue
				}
				if r.Profile.Capabilities[k].State != profile.Supported {
					t.Errorf("%s: %s", k, r.Evidence.Observations[k])
				}
			}
			e, err := parse(d.URL(), tc.scheme, d.CAFile)
			if err != nil {
				t.Fatal(err)
			}
			var engine backend = kingbase{e}
			if tc.scheme == "oceanbase" {
				engine = oceanbase{e}
			}
			c, err := pin(ctx, engine, e.address)
			if err != nil {
				t.Fatal("control connection not verified")
			}
			defer c.Close()
			f := &fixture{engine: engine, queries: engine.queries(), control: c, address: e.address}
			if err := f.guard(ctx); err != nil {
				t.Fatal("second guard acquisition failed", err)
			}
			if err := f.checkEmpty(ctx); err != nil {
				t.Fatal("schema not empty after first probe", err)
			}
			if err := f.setup(ctx); err != nil {
				t.Fatal("second table setup failed", err)
			}
			tx, err := f.locked(ctx, 1)
			if err != nil {
				t.Fatal("worker transaction failed")
			}
			if ok, err := engine.guard(ctx, c, 1, release); err != nil || !ok {
				t.Fatal("failed to simulate guard loss")
			}
			if !errors.Is(tx.Commit(), errGuard) || f.unchanged(ctx) != nil {
				t.Fatal("writer committed after losing namespace lock")
			}
			if _, err = f.fresh(ctx, e.address); !errors.Is(err, errGuard) {
				t.Fatal("reconnected after loss of exclusive control")
			}
			if !errors.Is(f.cleanup(ctx), errGuard) || f.checkEmpty(ctx) == nil {
				t.Fatal("cleanup without exclusive control")
			}
			// Only this fixture container, including all its tables, is removed.
		})
	}
}
