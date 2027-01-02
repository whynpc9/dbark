//go:build kingbasees

package main_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target/sqlprobe"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestKingbaseFixture(t *testing.T) {
	checkSQLTarget(t, "kingbasees", "kingbasees", sqlprobe.KingbaseDriver)
}

// The accounts are valid. Only the mode of the instance rules it out.
func TestKingbaseOtherMode(t *testing.T) {
	d := testkit.StartKingbaseMode(t, "oracle")
	d.PreparePrograms(t)
	sandbox, business := d.ProgramURLs()
	dir := filepath.Join(t.TempDir(), "profile")
	out := testkit.BuildTagged(t, "adapter-probe", "kingbasees").RunEnv(t, []string{"A=" + d.URL(), "B=" + sandbox, "C=" + business},
		"--target", "kingbasees", "--disposable-loopback", "--ca-file", d.CAFile, "--dsn-env", "A", "--sandbox-dsn-env", "B", "--business-dsn-env", "C", "--out", dir)
	r, err := profile.Read(filepath.Join(dir, "profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Code != 3 || r.Profile.Environment.Mode != "oracle" || !strings.Contains(out.Stdout, `"programmability":"restricted"`) ||
		len(r.ProgramRestrictions()) == 0 || r.Evidence.Observations["disposable_schema"] != "not reached" {
		t.Fatalf("other compatibility mode accepted, exit=%d", out.Code)
	}
	for _, k := range profile.ProgramItems {
		if c := r.Profile.Capabilities[k]; c.State != profile.Unsupported || c.Provenance != "tested" ||
			c.Limitation != "only pg mode is supported for programs" || r.Evidence.Observations[k] != "server reported instance mode oracle" {
			t.Errorf("%s: %s, %s", k, c.State, c.Limitation)
		}
	}
}
