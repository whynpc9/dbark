package sandbox

import (
	"context"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/lint"
)

// TransactionTable belongs to the registered sandbox, but its rows are
// private to a session. The name cannot be supplied by a test or target SQL.
// Only the runner sees it. It is never a relation in the lint context.
func (g *Registry) TransactionTable() TableSpec {
	id := artifact.SHA256([]byte("dbark-procedure-transaction-v1:" + g.Hash))
	name := "DBARK_TX_" + strings.ToUpper(id[:20])
	return TableSpec{StableID: id, Name: name, DDL: "CREATE GLOBAL TEMPORARY TABLE " + name + " (N INT NOT NULL) ON COMMIT PRESERVE ROWS"}
}

// Both compile and verify require a registered witness and enforce the
// disjoint names before the adapter can create anything.
func (g *Registry) validTables(j Job, transitive bool) bool {
	if !validViews(j, transitive) {
		return false
	}
	if routineKind(j.Context) != Procedure && routineKind(j.Context) != Trigger {
		return true
	}
	m := g.TransactionTable()
	n := 0
	if j.Context.Target.Name == m.Name || j.Context.StableID == m.StableID || slices.ContainsFunc(j.Routines, func(r RoutineSpec) bool { return r.StableID == m.StableID || r.Name == m.Name }) {
		return false
	}
	for _, o := range j.Tables {
		if o.Name == m.Name || o.StableID == m.StableID {
			if o != m {
				return false
			}
			n++
		}
	}
	return n == 1
}

// Rebuild replaces only the registered fixture tables of the current
// procedure, using the exact DDL that compiled it. The caller holds the
// sandbox lock. Recompiling and checking the original procedure binds new
// compile evidence to the new physical dependencies.
func (g *Registry) Rebuild(ctx context.Context, t Target, j Job) (Report, error) {
	var report Report
	c := j.Context
	if routineKind(c) != Procedure || len(j.Routines) != 0 || len(j.Tables) != len(c.Relations)+1 ||
		!slices.Contains(j.Tables, g.TransactionTable()) {
		return report, artifact.ErrInvalid
	}
	planned := make(map[string]TableSpec)
	for _, spec := range j.Tables {
		if _, dup := planned[spec.StableID]; dup {
			return report, artifact.ErrInvalid
		}
		planned[spec.StableID] = spec
	}
	for _, r := range c.Relations {
		if spec, ok := planned[r.StableID]; !ok || spec.Name != r.Name || spec == g.TransactionTable() {
			return report, artifact.ErrInvalid
		}
	}
	if err := g.Verify(ctx, t, j); err != nil {
		return report, err
	}
	live := make(map[string]Physical)
	for _, r := range c.Relations {
		o := g.Objects[r.StableID]
		if err := g.drop(ctx, t, r.StableID, Physical{Name: o.Name, Kind: o.Kind, ID: o.PhysicalID}); err != nil {
			return report, err
		}
		if err := g.table(ctx, t, live, planned[r.StableID]); err != nil {
			return report, err
		}
	}
	o := g.Objects[c.StableID]
	p := Physical{Name: o.Name, Kind: o.Kind, ID: o.PhysicalID, Valid: true}
	if d, err := t.Diagnose(ctx, p); err != nil {
		return report, err
	} else if d != nil {
		return report, ErrNotCompiled
	}
	if err := g.Verify(ctx, t, j); err != nil {
		return report, err
	}
	back, err := t.Readback(ctx, p, string(j.SQL))
	if err != nil {
		return report, err
	}
	if !back.Valid || len(judge(c, g.Identity.Namespace, back)) > 0 {
		return report, ErrNotCompiled
	}
	return Report{FormatVersion: CompileVersion, Status: "compiled", StableID: c.StableID, Registration: g.Hash, TargetSHA256: o.SQLSHA256,
		Readback: &back, Findings: []lint.Finding{}, Diagnostics: []Diagnostic{}}, nil
}
