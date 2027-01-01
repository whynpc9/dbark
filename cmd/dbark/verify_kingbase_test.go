//go:build kingbasees

package main_test

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestKingbaseVerification(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and KingbaseES")
	}
	db := pgSource25(t)
	d := testkit.StartSQLTarget(t, "kingbasees")
	bin := testkit.BuildTagged(t, "dbark", "kingbasees")
	kbVerification(t, db, d, bin)
}

func kbVerification(t *testing.T, db testkit.Database, d testkit.SQLTarget, bin testkit.Binary) {
	t.Helper()
	fault := testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults")
	t.Run("short_capture", func(t *testing.T) {
		m := kbIsolated(t, db, d, fault, "dbark_short28")
		m.env = append(m.env, "DBARK_TEST_POINT=capture_short_cursor")
		m.capture(t, "bad.json", 3)
		if _, err := os.Stat(m.file("bad.json")); !os.IsNotExist(err) {
			t.Fatal("sealed short source cursor")
		}
	})
	for i, point := range []string{"transfer_omit_tail", "transfer_abnormal_eof"} {
		t.Run(point, func(t *testing.T) {
			ns := fmt.Sprintf("dbark_eof28_%d", i)
			m := kbIsolated(t, db, d, fault, ns)
			sealed := m.capture(t, "capture.json", 0)
			m.env = append(m.env, "DBARK_TEST_POINT="+point)
			out := fault.RunIn(t, m.dir, m.env, m.applyArgs("run")...)
			m.safe(t, out.Stdout+out.Stderr)
			if out.Code != 3 && out.Code != 7 {
				t.Fatal("failure to deliver tail", out.Code)
			}
			pos := slices.IndexFunc(sealed.Tables, func(table capture.Table) bool { return table.Rows == 5 })
			if pos < 0 || len(sealed.Tables[pos].Chunks) != 3 {
				t.Fatal("bad ranges")
			}
			table := sealed.Tables[pos]
			got := kbSQL(t, d, fmt.Sprintf(`SELECT
 (SELECT count(*) FROM %[1]s."TABLE_RECEIPTS" WHERE table_id='%[2]s'),
 (SELECT count(*) FROM %[1]s."CHUNK_RECEIPTS" WHERE chunk_id='%[3]s' AND completed),
 (SELECT count(*) FROM %[1]s."CHUNK_RECEIPTS" WHERE chunk_id='%[4]s'),
 (SELECT count(*) FROM %[1]s."sale""25"),job_state FROM %[1]s."MIGRATION_JOBS";`, ns, table.ID, table.Chunks[1].ID, table.Chunks[2].ID))
			if got != "0|1|0|4|LOADING" {
				t.Fatal("missing tail accepted", got)
			}
		})
	}
	t.Run("independent_scan", func(t *testing.T) {
		m := kbIsolated(t, db, d, bin, "dbark_verify28")
		m.verifyMissingRange(t)
	})
	var m *migration
	sourceOrder := `SET search_path=src; SELECT string_agg(label, '' ORDER BY label) FROM "sale""25" WHERE label IN ('a','Z');`
	if db.Kind == "sqlserver" {
		db.SQL(t, `UPDATE dbark8.dbo.[sale"25] SET label='Z',id=101 WHERE id=9223372036854775807;
UPDATE dbark8.dbo.[sale"25] SET label='a' WHERE id=-1;`)
		sourceOrder = `SELECT STRING_AGG(label,'') WITHIN GROUP (ORDER BY label) FROM dbark8.dbo.[sale"25] WHERE label IN ('a','Z')`
		m = sqlKBConfig(db, bin, "dbark_probe", d.URL(), d.CAFile).migration(t)
		m.crossApprove(t, m.crossInspect(t))
	} else {
		db.SQL(t, `UPDATE src."sale""25" SET label='Z',id=101 WHERE id=9223372036854775807;
 UPDATE src."sale""25" SET label='a' WHERE id=-1;`)
		m = pgMigration(t, db, bin, "dbark_probe", d.URL(), d.CAFile)
		m.pgApprove(t)
	}
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	m.planForResume(t)
	t.Run("opposite_order", func(t *testing.T) {
		const ordered = `SELECT string_agg(label, '' ORDER BY label) FROM "sale""25" WHERE label IN ('a','Z');`
		if db.SQL(t, sourceOrder) != "aZ" || kbSQL(t, d, "SET search_path=dbark_probe; "+ordered) != "Za" {
			t.Fatal("fixture failed to demonstrate different collation order")
		}
		m.kbReady(t)
	})
	for _, tc := range []struct{ name, change, restore string }{
		{"extra_row", `INSERT INTO dbark_probe."sale""25" (id,qty) VALUES (9007199254740994,42);`, `DELETE FROM dbark_probe."sale""25" WHERE id=9007199254740994;`},
		{"same_count", `UPDATE dbark_probe."sale""25" SET label='A' WHERE id=-1;`, `UPDATE dbark_probe."sale""25" SET label='a' WHERE id=-1;`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kbSQL(t, d, tc.change)
			r := m.verify(t, 6)
			if r.Status != "BLOCKED" || r.Coverage.Matched != 1 || m.status(t).Status != "BLOCKED" {
				t.Fatal("content drift passed")
			}
			kbSQL(t, d, tc.restore)
			m.kbReady(t)
		})
	}
}
