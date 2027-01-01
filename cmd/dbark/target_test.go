//go:build dm8 || kingbasees

package main_test

import (
	"os"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/verify"
)

func (m migration) applyArgs(dir string) []string {
	return []string{"apply", "--plan", "approved/plan.json", "--expected-plan-hash", m.plan.PlanHash,
		"--capture", "capture.json", "--expected-capture-hash", m.hash, "--run-dir", dir, "--yes"}
}

func (m migration) verify(t *testing.T, code int) verify.Report {
	t.Helper()
	m.cli(t, code, "verify", "--level", "full", "--run-dir", "run")
	doc := readFile(t, m.file("run/verify.json"))
	m.safe(t, doc)
	var r verify.Report
	if artifact.Decode([]byte(doc), &r) != nil || r.RunID == "" || r.PlanHash != m.plan.PlanHash || r.CaptureHash != m.hash ||
		r.ReadyForCutover != (code == 0) || r.EvidenceLevel != m.plan.Policy.Consistency || r.BucketBits != m.plan.Verification.BucketBits {
		t.Fatal("invalid verification report")
	}
	run, err := load.Read(m.file("run"))
	if err != nil || run.Status != r.Status || run.RunID != r.RunID || run.ReadyForCutover != r.ReadyForCutover || run.IdentityHash != r.IdentityHash {
		t.Fatal("run state does not match report")
	}
	if files, err := os.ReadDir(m.file("scratch")); err != nil || len(files) != 0 {
		t.Fatal("unexpected temporary files", err)
	}
	return r
}
