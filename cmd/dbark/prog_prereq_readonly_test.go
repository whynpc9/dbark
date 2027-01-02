//go:build dm8 && linux

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func TestPrereqReadonlySQLServerDM8(t *testing.T) {
	r := startReadonlyData(t, true)
	r.db.SQL(t, "ALTER DATABASE prog35 SET READ_ONLY")
	approval := r.approve(t, 0, func() string { return "READ ONLY [dbo].[pure40]" })
	result := r.tested(t, approval)
	d := r.review(t, difftest.ProductionReadonly, approval, result)
	r.replay(t, r.operator, d, false, 7, nil)
	r.replay(t, r.operator, d, true, 0, nil)
	before := r.sourceCalls(t)

	// Only the artifact key is available from this point. A read-only
	// approval never authorizes extra executions at bundle or plan time.
	offline := r.operator
	offline.Env = []string{"KEY35=" + r.key, "SRC35=", "BOX35=", "DST35=", "TWIN35=", "WIT35="}
	out := r.command(t, offline, 0, "bundle", "--prereq")
	var b struct {
		Hash string `json:"prereq_hash"`
	}
	if json.Unmarshal([]byte(out.Stdout), &b) != nil || !review.Digest(b.Hash) {
		t.Fatal("missing authenticated prerequisite digest")
	}
	m := &migration{bin: r.bin, db: r.db, dir: r.dir, env: offline.Env, private: append(r.private, r.key)}
	build := func(dir string, code int) {
		t.Helper()
		m.cli(t, code, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", dir,
			"--prereq", "prog/prog-plan.json", "--expected-prereq-hash", b.Hash)
	}
	build("readonly", 0)
	var p plan.Plan
	if artifact.Decode([]byte(readFile(t, m.file("readonly/plan.json"))), &p) != nil || !p.Executable ||
		p.Prerequisites == nil || len(p.Prerequisites.Units) != 1 {
		t.Fatal("no executable plan from the approved comparison")
	}
	u := p.Prerequisites.Units[0]
	if u.ReviewHash != d.ReviewHash || u.TestResultHash != result || u.Method != review.Interactive ||
		u.Conditions.Mode != disposition.Tested || len(u.Conditions.Differences)+len(u.Conditions.Decisions) != 0 {
		t.Fatal("changed approval, source evidence or release conditions")
	}
	if err := os.Rename(filepath.Join(r.path, workspace.ReadonlyApprovalFile), m.file("held-approval")); err != nil {
		t.Fatal(err)
	}
	r.command(t, offline, 7, "bundle", "--prereq")
	build("withdrawn", 7)
	if r.sourceCalls(t) != before {
		t.Fatal("offline commands reached the source function")
	}
}
