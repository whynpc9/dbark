//go:build oceanbase

package main_test

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestOceanBaseReleaseExcludesFaults(t *testing.T) {
	bin := testkit.BuildTagged(t, "dbark", "oceanbase")
	b, err := os.ReadFile(string(bin))
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"DBARK_TEST_POINT", "DBARK_TEST_CHUNK", "DBARK_TEST_PROXY", "DBARK_PAUSED", "DBARK_BATCH", "DBARK_WEAK", "ob_before_table_commit", "ob_before_table_receipt", "ob_weak_read", "after_control_ddl", "after_view_ddl", "after_foreign_ddl", "slow_append", "capture_short_cursor", "transfer_omit_tail", "transfer_abnormal_eof"} {
		if bytes.Contains(b, []byte(marker)) {
			t.Fatal("fault hook in release", marker)
		}
	}
}

func (s oceanSuite) verification(t *testing.T) {
	db := s.sourceDB(t)
	t.Run("short_capture", func(t *testing.T) {
		_, m := s.approved(t, db)
		m.bin = s.fault
		m.env = append(m.env, "DBARK_TEST_POINT=capture_short_cursor")
		m.capture(t, "bad.json", 3)
		if _, err := os.Stat(m.file("bad.json")); !os.IsNotExist(err) {
			t.Fatal("sealed short cursor")
		}
	})
	for _, point := range []string{"transfer_omit_tail", "transfer_abnormal_eof"} {
		t.Run(point, func(t *testing.T) {
			f, m := s.approved(t, db)
			sealed := m.capture(t, "capture.json", 0)
			out := s.fault.RunIn(t, m.dir, append(m.env, "DBARK_TEST_POINT="+point), m.applyArgs("run")...)
			m.safe(t, out.Stdout+out.Stderr)
			if out.Code != 7 && out.Code != 3 {
				t.Fatal("short read exit", out.Code)
			}
			i := slices.IndexFunc(sealed.Tables, func(o capture.Table) bool { return o.Rows == 5 })
			if i < 0 || len(sealed.Tables[i].Chunks) != 3 {
				t.Fatal("bad tail ranges")
			}
			table := sealed.Tables[i]
			if got := s.sql(t, f, fmt.Sprintf(`SELECT
                (SELECT COUNT(*) FROM table_receipts WHERE table_id='%s'),
                (SELECT COUNT(*) FROM chunk_receipts WHERE chunk_id='%s' AND completed=1),
                (SELECT COUNT(*) FROM chunk_receipts WHERE chunk_id='%s'),
                (SELECT COUNT(*) FROM sale30),job_state FROM migration_jobs`, table.ID, table.Chunks[1].ID, table.Chunks[2].ID)); got != "0\t1\t0\t4\tLOADING" {
				t.Fatal("truncated transfer acknowledged", got)
			}
		})
	}
	t.Run("independent_scan", func(t *testing.T) {
		_, m := s.approved(t, db)
		m.verifyMissingRange(t)
	})
	order := `SELECT string_agg(label,'' ORDER BY label) FROM src.sale30 WHERE label IN ('a','Z');`
	if s.source == "sqlserver" {
		db.SQL(t, "UPDATE dbark8.dbo.sale30 SET id=101 WHERE id=9223372036854775807;")
		order = `SELECT STRING_AGG(label,'') WITHIN GROUP(ORDER BY label) FROM dbark8.dbo.sale30 WHERE label IN ('a','Z')`
	} else {
		db.SQL(t, "UPDATE src.sale30 SET id=101 WHERE id=9223372036854775807;")
	}
	f, m := s.approved(t, db)
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	m.planForResume(t)
	t.Run("opposite_order", func(t *testing.T) {
		if db.SQL(t, order) != "aZ" || s.sql(t, f, "SELECT GROUP_CONCAT(label ORDER BY label SEPARATOR '') FROM sale30 WHERE label IN ('a','Z')") != "Za" {
			t.Fatal("opposite sort order not observed")
		}
		m.verify(t, 0)
	})
	for _, tc := range []struct{ name, change, restore string }{
		{"extra_row", "INSERT INTO sale30(id,qty) VALUES(9007199254740994,42)", "DELETE FROM sale30 WHERE id=9007199254740994"},
		{"same_count", "UPDATE sale30 SET label='A' WHERE id=9007199254740993", "UPDATE sale30 SET label='a' WHERE id=9007199254740993"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.sql(t, f, tc.change)
			if r := m.verify(t, 6); r.Status != "BLOCKED" || r.Coverage.Matched != 1 || m.status(t).Status != "BLOCKED" {
				t.Fatal("content drift accepted")
			}
			s.sql(t, f, tc.restore)
			m.verify(t, 0)
		})
	}
}
