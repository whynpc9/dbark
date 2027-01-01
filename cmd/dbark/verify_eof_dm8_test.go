//go:build dm8

package main_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/value"
)

// V01. Use actual cursors, standalone captures and target receipts. Only
// the test build can alter the final read of a source query.
func TestVerifySQLServerDM8SourceEOF(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-verify")
	}
	dest := testkit.StartDM8(t)
	dsn, root := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults"), dsn, root)
	t.Run("short initial cursor", func(t *testing.T) {
		bad := *m
		bad.env = append(slices.Clone(m.env), "DBARK_TEST_POINT=capture_short_cursor")
		bad.capture(t, "short.json", 3)
		if _, err := os.Stat(m.file("short.json")); !os.IsNotExist(err) {
			t.Fatal("sealed incomplete capture")
		}
	})
	for _, tc := range []struct{ schema, point string }{{"SHORT21", "transfer_omit_tail"}, {"EOF21", "transfer_abnormal_eof"}} {
		t.Run(tc.point, func(t *testing.T) {
			c := isolated(t, dest, m, tc.schema)
			env := append(slices.Clone(c.env), "DBARK_TEST_POINT="+tc.point)
			out := c.bin.RunIn(t, c.dir, env, c.applyArgs("run")...)
			c.safe(t, out.Stdout+out.Stderr)
			if out.Code != 3 && out.Code != 7 {
				t.Fatal("unexpected terminal read result", out)
			}
			i := slices.IndexFunc(c.sealed.Tables, func(table capture.Table) bool { return table.Rows == 5 })
			table := c.sealed.Tables[i]
			dest.AssertSQL(t, c.sql(`NOT EXISTS (SELECT 1 FROM SCHEMA10.TABLE_RECEIPTS WHERE TABLE_ID='`+table.ID+`')
 AND NOT EXISTS (SELECT 1 FROM SCHEMA10.CHUNK_RECEIPTS WHERE CHUNK_ID='`+table.Chunks[2].ID+`' AND DATA_DIGEST IS NOT NULL)
 AND EXISTS (SELECT 1 FROM SCHEMA10.CHUNK_RECEIPTS WHERE CHUNK_ID='`+table.Chunks[1].ID+`' AND DATA_DIGEST IS NOT NULL)
 AND NOT EXISTS (SELECT 1 FROM SCHEMA10.MIGRATION_JOBS WHERE JOB_STATE IN ('DATA_LOADED','READY_FOR_CUTOVER'))`))
		})
	}
	t.Run("independent coverage rejects missing range", func(t *testing.T) {
		sealed := m.capture(t, "capture.json", 0)
		i := slices.IndexFunc(sealed.Tables, func(table capture.Table) bool { return table.Rows == 5 })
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
		enc, err := value.New(o.StableID, m.plan.Rules, o.Columns)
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
	})
}
