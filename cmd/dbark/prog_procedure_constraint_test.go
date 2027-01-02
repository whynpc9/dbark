//go:build dm8

package main_test

import (
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// The SQL Server session runs with XACT_ABORT ON. Violating NOT NULL rolls
// back the caller's transaction. DM8 leaves it open unless the handler
// rolls it back before rethrowing. The table rows alone agree.
func procedureNotNull(t *testing.T, d *diffRun) {
	const name = "dbo.p_not_null"
	const body = `CREATE PROCEDURE "p_not_null"(DELTA INT) AS
BEGIN
 UPDATE "Ledger" SET "qty"="qty"+DELTA WHERE "id"=1;
`
	d.a.Write(t, name, "tests/cases.yaml", procedureSuite(t, d, name, []corpusCase{
		{"not-null", "fixture: {" + ledgerRows + "}\ncall: {arguments: {delta: null}}\nobserve: {tables: true, result_sets: [], rowcount: true, error: true}"},
	}))
	for _, tc := range []struct {
		suffix, targetTx, reason string
		exit                     int
	}{
		{"END;", difftest.Open, "transaction_differs", 6},
		{"EXCEPTION WHEN OTHERS THEN ROLLBACK; RAISE; END;", difftest.RolledBack, "", 0},
	} {
		d.compile(t, name, body+tc.suffix)
		d.test(t, tc.exit, name)
		data, err := artifact.ReadPrivate(d.a.Workspace(t, name), workspace.ResultFile("test"), 1<<20)
		var r difftest.Report
		if err != nil || artifact.Decode(data, &r) != nil || !r.ValidHash() || len(r.Cases) != 1 || r.Verifiable() != (tc.exit == 0) {
			t.Fatal("invalid constraint evidence")
		}
		k := r.Cases[0]
		if k.Reason != tc.reason || k.Difference != nil || (tc.exit == 0 && k.Verdict != difftest.Equal) || (tc.exit != 0 && k.Verdict != difftest.Differ) {
			t.Fatal("a matching error category must not conceal a changed transaction")
		}
		check := func(list []difftest.Observed, transaction string) {
			t.Helper()
			if len(list) != difftest.Repetitions {
				t.Fatal("missing constraint repeat")
			}
			for _, o := range list {
				e := o.Effects
				if o.Kind != "error" || o.Category != difftest.Constraint || o.Code != "" || o.Message != "" || e == nil ||
					e.Transaction != transaction || e.RolledBack != (transaction == difftest.RolledBack) || e.PartialWrites || e.DurableWrites ||
					len(e.Initial) != 1 || !slices.Equal(e.Initial, e.Tables) || !slices.Equal(e.Initial, e.Durable) {
					t.Fatal("unproven constraint outcome")
				}
			}
		}
		check(k.Source, difftest.RolledBack)
		check(k.Target, tc.targetTx)
	}
}
