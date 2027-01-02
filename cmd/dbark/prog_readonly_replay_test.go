//go:build dm8 && linux

package main_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/readonly"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Measured only by the disposable fixture's admin. Inlining is disabled
// in this fixture so every call contributes to the cached plan's counter.
func (r *readonlyRun) sourceCalls(t *testing.T) int {
	t.Helper()
	count, err := strconv.Atoi(r.db.SQL(t, `SELECT COALESCE(SUM(execution_count),0) FROM sys.dm_exec_function_stats
 WHERE database_id=DB_ID(N'prog35') AND object_id=OBJECT_ID(N'prog35.dbo.pure40')`))
	if err != nil {
		t.Fatal("source call counter unavailable")
	}
	return count
}

func (r *readonlyRun) review(t *testing.T, side, approval, result string) review.Document {
	t.Helper()
	// Neither the source credential nor the artifact key is in this environment.
	out := r.a.CLI(t, "review", readonlyObject)
	if out.Code != 0 {
		t.Fatal("offline review failed", out.Code, out.Stderr)
	}
	var d review.Document
	raw := r.privateFile(t, workspace.ReviewFile)
	if artifact.Decode(raw, &d) != nil || d.Test == nil || d.Test.SourceSide != side || d.Test.ReadonlyApproval != approval ||
		d.Test.ResultHash != result || d.Binding.TestResultHash != result || !strings.Contains(out.Stdout, d.ReviewHash) {
		t.Fatal("reviewed execution evidence does not match")
	}
	md := string(r.privateFile(t, workspace.ReviewMD))
	other := difftest.SourceTwin
	if side == difftest.SourceTwin {
		other = difftest.ProductionReadonly
	}
	if strings.Contains(md, other) || strings.Contains(string(raw), other) {
		t.Fatal("review shows a conflicting execution side")
	}
	if !strings.Contains(md, side) || !strings.Contains(md, approval) || strings.Contains(md, "value_hmac_sha256") || strings.Contains(string(raw), "value_hmac_sha256") {
		t.Fatal("incomplete or over-disclosing review")
	}
	return d
}

func (r *readonlyRun) replay(t *testing.T, a testkit.Agent, d review.Document, production bool, code int, during func()) {
	t.Helper()
	args := []string{"prog", "approve", readonlyObject, "--approver", "operator40", "--config", "migration.yaml", "--json"}
	if production {
		args = append(args, "--production-readonly")
	}
	before := r.sourceCalls(t)
	prompted := false
	out := r.bin.RunTTYWith(t, r.dir, a.Env, "name to approve: ", func() string {
		prompted = true
		if during != nil {
			during()
		}
		return d.Name + "\n" + d.ReviewHash
	}, args...)
	r.operator.Check(t, out)
	if out.Code != code || (during != nil && !prompted) {
		t.Fatalf("approval replay wanted %d, got %d (prompt %t, %s)", code, out.Code, prompted, out.Stderr)
	}
	after := r.sourceCalls(t)
	if code != 0 {
		// Only a live identity/definition mismatch requires a catalog
		// read. The execution counter must stay unchanged in either case.
		checkedLive := strings.Contains(out.Stderr, "checking the selected source")
		if before != after || checkedLive != strings.Contains(out.Stderr, readonly.ErrProtection.Error()) || out.Stdout != "" {
			t.Fatal("refusal reached execution or issued an approval")
		}
		return
	}
	if !prompted || !strings.Contains(out.Stderr, d.Test.SourceSide) || !strings.Contains(out.Stderr, d.Test.ReadonlyApproval) ||
		!strings.Contains(out.Stdout, `"state":"approved"`) || after != before+2 {
		t.Fatal("approval did not replay the reviewed test exactly twice", before, after)
	}
	var record review.Record
	if artifact.Decode(r.privateFile(t, workspace.ResultFile("approve")), &record) != nil || record.Check(d.Binding) != nil {
		t.Fatal("approval did not authenticate reviewed inputs")
	}
}

func (r *readonlyRun) replayChecks(t *testing.T, approval, hash string) {
	t.Helper()
	d := r.review(t, difftest.ProductionReadonly, approval, hash)
	if r.sourceCalls(t) < 2 {
		t.Fatal("positive control did not reach source")
	}
	r.replay(t, r.operator, d, false, 7, nil)
	wrong := r.operator
	wrong.Env = []string{"SRC35=" + r.reader, "BOX35=" + r.box, "KEY35=" + operatorKey(t)}
	r.replay(t, wrong, d, true, 7, nil)

	// The decision can disappear while a human reads the prompt.
	path := filepath.Join(r.path, workspace.ReadonlyApprovalFile)
	backup := filepath.Join(r.dir, "held-approval")
	r.replay(t, r.operator, d, true, 7, func() {
		if err := os.Rename(path, backup); err != nil {
			t.Fatal(err)
		}
	})
	if err := os.Rename(backup, path); err != nil {
		t.Fatal(err)
	}

	var restore func()
	r.replay(t, r.operator, d, true, 7, func() {
		restore = appendTo(t, filepath.Join(r.path, "tests/basic.yaml"), "# new input\n")
	})
	restore()

	// A new, correctly signed approval still cannot authorize the old review.
	var next string
	r.replay(t, r.operator, d, true, 7, func() {
		next = r.approve(t, 0, func() string { return "READ ONLY [dbo].[pure40]" })
	})
	r.replay(t, r.operator, d, true, 7, nil)
	if next == approval || len(next) != 64 {
		t.Fatal("replacement approval missing")
	}
	result := r.tested(t, next)
	again := r.review(t, difftest.ProductionReadonly, next, result)
	if hash == result || again.ReviewHash == d.ReviewHash || d.Binding.EvidenceHash == again.Binding.EvidenceHash {
		t.Fatal("replacement decision was not bound throughout the gates")
	}
	r.replay(t, r.operator, again, true, 0, nil)
}

// Introduce a registered twin only after the entire no-twin flow passed.
func (r *readonlyRun) twinChecks(t *testing.T) review.Document {
	t.Helper()
	const obj = readonlyObject
	r.restore(t, "twin35")
	path := filepath.Join(r.dir, "migration.yaml")
	text := strings.Replace(readFile(t, path), progAccounts, progAccounts+strings.ReplaceAll(twinAccount, "CA_FILE", r.db.CAFile), 1)
	writeFile(t, path, []byte(text))
	twin := "TWIN35=" + strings.Replace(r.src, "database=prog35", "database=twin35", 1)
	r.env = append(r.env, twin)
	r.run(t, 0, "twin", "init", "--config", "migration.yaml")
	r.db.SQL(t, "ALTER DATABASE prog35 SET READ_ONLY")
	state := func(want string) {
		t.Helper()
		out := r.a.CLI(t, "status", obj)
		if out.Code != 0 || !strings.Contains(out.Stdout, `"state":"`+want+`"`) {
			t.Fatal("expected", want, "after registration or approval change", out.Code)
		}
	}
	state("approved")
	bad := r.a
	bad.Env = []string{"TWIN35=" + r.reader, "BOX35=" + r.box, "SRC35=", "KEY35="}
	before := r.sourceCalls(t)
	for _, side := range []string{"source", "both"} {
		out := r.command(t, bad, 7, "test", obj, "--side", side)
		if !strings.Contains(out.Stderr, "is the production source") || r.sourceCalls(t) != before {
			t.Fatal("approved source leaked through the twin route", side)
		}
	}
	answer := func() string { return "READ ONLY [dbo].[pure40]" }
	r.approve(t, 0, answer)
	state("drafting") // the old deployment approval is now revoked
	r.compile(t, obj, readonlyTarget)
	a := r.a
	a.Env = []string{twin, "BOX35=" + r.box, "SRC35=", "KEY35="}
	out := r.command(t, a, 0, "test", obj)
	var report difftest.Report
	if artifact.Decode([]byte(readFile(t, filepath.Join(r.path, workspace.ResultFile("test")))), &report) != nil || !report.ValidHash() ||
		!report.Passed() || report.SourceSide != difftest.SourceTwin || !strings.Contains(out.Stdout, difftest.SourceTwin) ||
		report.Twin == "" || report.Withheld || report.ReadonlyApproval != "" || report.Inputs[workspace.InReadonlyApproval] != "" {
		t.Fatal("twin run inherited a production authorization")
	}
	d := r.review(t, difftest.SourceTwin, "", report.ResultHash)
	r.replay(t, r.operator, d, true, 7, nil) // no switching a twin review into production
	beforeTest := r.evidence(t, r.path)
	approval := r.approve(t, 0, answer)
	r.command(t, r.operator, 0, "test", obj, "--side", "source", "--production-readonly")
	if r.evidence(t, r.path) != beforeTest {
		t.Fatal("production diagnosis invalidated a twin test")
	}
	state("tested")
	// A fresh, full test is required to review the other route.
	return r.review(t, difftest.ProductionReadonly, approval, r.tested(t, approval))
}
