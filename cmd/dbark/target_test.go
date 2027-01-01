//go:build dm8 || kingbasees || oceanbase

package main_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/value"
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

// Exercise independent source coverage with the last transfer range removed.
func (m *migration) verifyMissingRange(t *testing.T) {
	t.Helper()
	sealed := m.capture(t, "capture.json", 0)
	i := slices.IndexFunc(sealed.Tables, func(table capture.Table) bool { return table.Rows == 5 })
	if i < 0 || len(sealed.Tables[i].Chunks) != 3 {
		t.Fatal("expected three ranges covering five rows")
	}
	table, o := sealed.Tables[i], m.plan.Tables()[i]
	cfg, err := config.Load(m.file("migration.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SRC8", strings.TrimPrefix(m.env[0], "SRC8="))
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	reader, err := capture.OpenRun(t.Context(), cfg, m.plan, m.file("freeze.json"), dir, sealed.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	enc, err := value.NewVersion(m.plan.CanonicalVersion(), o.StableID, m.plan.Rules, o.Columns)
	if err != nil {
		t.Fatal(err)
	}
	root, err := multiset.OpenSpool(m.file("scratch"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	table.Rows = 4
	table.Chunks = table.Chunks[:2]
	full, same, err := reader.MeasureSource(t.Context(), root, enc, o, table)
	if err != nil || same || full.ExactCount != 5 || full.Scanned != 5 {
		t.Fatal("transfer ranges limited independent verification", err)
	}
}

func (m migration) planForResume(t *testing.T) {
	t.Helper()
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
}

func targetTag(kind string) string {
	if kind == "oceanbase_mysql" {
		return "oceanbase"
	}
	return kind
}
