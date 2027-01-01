//go:build dm8

package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestResourcesSQLServerDM8Prior(t *testing.T) {
	prev := os.Getenv("DBARK_PRE_BUDGET_ROOT")
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_PRE_BUDGET_ROOT to the pre-budget v8 build")
	}
	t.Run("run", func(t *testing.T) { checkPriorBinding(t, prev, 3) })
	t.Run("package", func(t *testing.T) {
		root, err := filepath.Abs(prev)
		if err != nil {
			t.Fatal(err)
		}
		db := testkit.StartDM8(t)
		dsn, ca := db.Gateway(t)
		m := prepare(t, testkit.Binary(filepath.Join(root, "bin/dbark")), dsn, ca)
		profile, err := filepath.Abs("../../evidence/dm8/gateway/profile.json")
		if err != nil {
			t.Fatal(err)
		}
		m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.heap20 (n int, payload varbinary(1000))
INSERT dbo.heap20 VALUES (1,0x01),(1,0x01),(2,0x),(NULL,NULL)`)
		m.dir = t.TempDir()
		m.yaml = strings.Replace(m.yaml, profile, filepath.Join(root, "evidence/dm8/gateway/profile.json"), 1)
		m.approve(t)
		if m.plan.FormatVersion != plan.PackageVersion || m.plan.Chunking.MaxBytes != 0 {
			t.Fatal("expected an original v8 plan")
		}
		m.hash = m.exportPackage(t, "offline")
		m.env = []string{"SRC8=", m.env[1]}
		m.bin = testkit.BuildTagged(t, "dbark", "dm8")
		// Legacy contracts have no sealed byte ceiling. A local limit
		// still applies, with rejection before any target work.
		tight := strings.Replace(m.yaml, "limits: {", "limits: {chunk_max_bytes: 1, ", 1)
		writeFile(t, m.file("migration.yaml"), []byte(tight))
		m.cli(t, 3, m.importArgs("refused")...)
		if _, err := os.Lstat(m.file("refused")); !os.IsNotExist(err) {
			t.Fatal("resource failure started a run")
		}
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
		m.cli(t, 0, m.importArgs("run")...)
		m.cli(t, 0, "resume", "--run-dir", "run", "--package", "offline")
		m.cli(t, 0, "verify", "--run-dir", "run", "--package", "offline")
		r, err := load.Read(m.file("run"))
		if err != nil || !r.ReadyForCutover || r.LoadedRows != 9 || r.Resources == nil {
			t.Fatal("v8 package recovery", err)
		}
	})
}
