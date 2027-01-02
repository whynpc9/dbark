//go:build dm8

package main_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/testkit"
)

// DM8 returns 100 rows before the driver knows the size of a result. Read
// back a ledger with exactly that many receipts on the controller session.
func TestVerifySQLServerDM8HundredReceipts(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-verify")
	}
	dest := testkit.StartDM8(t)
	dsn, root := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, root)
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.boundary (id int NOT NULL PRIMARY KEY, n int)
INSERT dbo.boundary SELECT TOP 200 ROW_NUMBER() OVER (ORDER BY (SELECT 1)), 7 FROM sys.all_columns`)
	m.dir = t.TempDir()
	m.approve(t)
	sealed := m.capture(t, "capture.json", 0)
	if !slices.ContainsFunc(sealed.Tables, func(c capture.Table) bool { return len(c.Chunks) == 100 }) {
		t.Fatal("fixture does not reach the boundary")
	}
	m.cli(t, 0, m.applyArgs("run")...)
	out := m.cli(t, 0, "verify", "--plan", "approved/plan.json", "--run-dir", "run")
	if !strings.Contains(out, `"ready_for_cutover":true`) {
		t.Fatal("not verified", out)
	}
}
