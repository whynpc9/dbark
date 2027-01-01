//go:build kingbasees

package main_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

func kbIsolated(t *testing.T, db testkit.Database, d testkit.SQLTarget, bin testkit.Binary, ns string) *migration {
	t.Helper()
	m := kbFresh(t, db, d, bin, ns)
	if db.Kind == "sqlserver" {
		m.crossApprove(t, m.crossInspect(t))
	} else {
		m.pgApprove(t)
	}
	return m
}

func kbFresh(t *testing.T, db testkit.Database, d testkit.SQLTarget, bin testkit.Binary, ns string) *migration {
	t.Helper()
	password := "Db25" + rand.Text()
	kbSQL(t, d, "CREATE USER "+ns+" PASSWORD '"+password+"'; CREATE SCHEMA "+ns+" AUTHORIZATION "+ns+";")
	u, err := url.Parse(d.URL())
	if err != nil {
		t.Fatal("fixture URL")
	}
	u.User = url.UserPassword(ns, password)
	if db.Kind == "sqlserver" {
		return sqlKBConfig(db, bin, ns, u.String(), d.CAFile).migration(t)
	}
	return pgMigration(t, db, bin, ns, u.String(), d.CAFile)
}

func kbInterrupted(t *testing.T, d testkit.SQLTarget, m *migration) interruptedChunk {
	t.Helper()
	sealed := m.capture(t, "capture.json", 0)
	var id string
	for _, tbl := range sealed.Tables {
		if len(tbl.Chunks) == 3 && tbl.Chunks[1].Rows == 2 {
			id = tbl.Chunks[1].ID
		}
	}
	if id == "" {
		t.Fatal("missing two-row middle chunk")
	}
	ns := m.plan.Target.Namespace
	visible := func(t *testing.T, committed bool) {
		t.Helper()
		want := "2|0|0"
		if committed {
			want = "4|1|0"
		}
		got := kbSQL(t, d, fmt.Sprintf(`SELECT (SELECT count(*) FROM %[1]s."sale""25"),
   count(*) FILTER(WHERE chunk_id='%[2]s'),count(*) FILTER(WHERE NOT completed OR claim_pid<>final_pid OR claim_xid<>final_xid)
   FROM %[1]s."CHUNK_RECEIPTS";`, ns, id))
		if got != want {
			t.Fatalf("visible data, receipts or transaction identity %s, want %s", got, want)
		}
	}
	wait := func(t *testing.T) {
		t.Helper()
		// Confirm a real waiter on the unique INSERT, with the earlier
		// transaction still alive and invisible to a committed reader.
		waiter := fmt.Sprintf(`SELECT w.pid,h.pid,w.query_start FROM pg_stat_activity w JOIN pg_stat_activity h ON h.pid=ANY(pg_blocking_pids(w.pid))
    WHERE w.usename='%[1]s' AND h.usename='%[1]s' AND w.pid<>h.pid AND w.wait_event_type='Lock'
    AND w.query LIKE 'INSERT INTO "%%"."CHUNK_RECEIPTS"%%';`, ns)
		until := time.Now().Add(8 * time.Second)
		for {
			if got := kbSQL(t, d, waiter); got != "" && !strings.Contains(got, "\n") {
				// Hold the real COMMIT beyond the probe's 12-second timeout.
				// The same INSERT must still be waiting, without a retry.
				visible(t, false)
				select {
				case <-t.Context().Done():
					t.Fatal("cancelled while observing receipt claim")
				case <-time.After(13 * time.Second):
				}
				if kbSQL(t, d, waiter) != got {
					t.Fatal("receipt claim did not survive a long lock wait")
				}
				break
			}
			if time.Now().After(until) {
				t.Fatal("no serialized receipt claim")
			}
			time.Sleep(50 * time.Millisecond)
		}
		visible(t, false)
	}
	return interruptedChunk{m, id, visible, wait}
}

func TestPostgresKingbaseRecovery(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and licensed KingbaseES")
	}
	db := pgSource25(t)
	d := testkit.StartSQLTarget(t, "kingbasees")
	bin := testkit.BuildTagged(t, "dbark", "kingbasees")
	kbRecovery(t, db, d, bin, testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults"))
}

func kbRecovery(t *testing.T, db testkit.Database, d testkit.SQLTarget, bin, fault testkit.Binary) {
	t.Helper()
	t.Run("after_ddl_commit", func(t *testing.T) {
		const ns = "dbark_preparing_25"
		m := kbIsolated(t, db, d, bin, ns)
		m.capture(t, "capture.json", 0)
		out := fault.RunIn(t, m.dir, append(m.env, "DBARK_TEST_POINT=after_ddl"), m.applyArgs("run")...)
		m.safe(t, out.Stdout+out.Stderr)
		if out.Code != 99 || !strings.Contains(out.Stderr, "DBARK_PAUSED after_ddl") {
			t.Fatal("missing interruption after transactional DDL")
		}
		if s := m.status(t); s.Status != "PREPARING" || s.Target.CompletedChunks != 0 {
			t.Fatal("premature loading")
		}
		oid := func() string { return kbSQL(t, d, `SELECT 'dbark_preparing_25.empty25'::regclass::oid;`) }
		before := oid()
		if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
			t.Fatal(err)
		}
		m.cli(t, 0, "resume", "--run-dir", "run")
		if oid() != before {
			t.Fatal("repeated committed DDL")
		}
		m.kbReady(t)
		// A cached READY flag and unchanged chunk counts cannot stand in
		// for a missing table receipt, even for the empty table.
		kbSQL(t, d, `DELETE FROM dbark_preparing_25."TABLE_RECEIPTS" WHERE row_qty=0;`)
		m.cli(t, 7, "status", "--run-dir", "run")
		m.cli(t, 7, "verify", "--run-dir", "run")
	})
	t.Run("receipt_drift", func(t *testing.T) {
		const ns = "dbark_receipt_25"
		m := kbIsolated(t, db, d, bin, ns)
		c := kbInterrupted(t, d, m)
		proxy, err := faultproxy.Start(t.Context(), d.Address)
		if err != nil {
			t.Fatal(err)
		}
		defer proxy.Close()
		c.disrupt(t, fault, "after_claim", "kill", proxy)
		kbSQL(t, d, `UPDATE dbark_receipt_25."CHUNK_RECEIPTS" SET descriptor=repeat('0',64) WHERE row_qty>0;`)
		m.cli(t, 7, "resume", "--run-dir", "run", "--plan", "approved/plan.json")
		m.cli(t, 7, "status", "--run-dir", "run")
		c.visible(t, false)
	})
	t.Run("new_writer_session", func(t *testing.T) {
		const ns = "dbark_session_25"
		m := kbIsolated(t, db, d, bin, ns)
		c := kbInterrupted(t, d, m)
		proxy, err := faultproxy.Start(t.Context(), d.Address)
		if err != nil {
			t.Fatal(err)
		}
		defer proxy.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		paused := c.pauseChunk(t, ctx, fault, "before_session", proxy)
		// Both the controller and its receipt read have passed. Only a new
		// writer can observe this newly incompatible session configuration.
		kbSQL(t, d, "ALTER ROLE "+ns+" SET ora_input_emptystr_isnull=on;")
		if _, err := paused.stdin.Write([]byte("g")); err != nil {
			t.Fatal(err)
		}
		paused.stdin.Close()
		for paused.scan.Scan() {
			m.safe(t, paused.scan.Text())
		}
		if err := paused.cmd.Wait(); err == nil || paused.cmd.ProcessState.ExitCode() != 3 {
			t.Fatal("writer accepted a conflicting empty-string setting")
		}
		m.safe(t, paused.out.String())
		c.visible(t, false)
		kbSQL(t, d, "ALTER ROLE "+ns+" RESET ora_input_emptystr_isnull;")
		if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
			t.Fatal(err)
		}
		c.resume(t, nil, false)
		m.kbReady(t)
	})
	for i, tc := range []struct{ name, point, action string }{
		{"R-T01", "before_claim", "kill"},
		{"R-T02", "after_claim", "kill"},
		{"R-T03", "first_row", "cancel"},
		{"R-T04", "before_receipt", "disconnect"},
		{"R-T05", "before_commit", "disconnect"},
		{"R-T06", "before_commit", "drop"},
		{"R-T07", "before_commit", "delay"},
		{"R-T12/missing", "after_claim", "kill"},
		{"R-T12/corrupt", "before_commit", "drop"},
		{"R-T12/ahead", "before_receipt", "disconnect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns := fmt.Sprintf("dbark_recovery_%02d", i)
			m := kbIsolated(t, db, d, bin, ns)
			c := kbInterrupted(t, d, m)
			proxy, err := faultproxy.Start(t.Context(), d.Address)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			before := c.disrupt(t, fault, tc.point, tc.action, proxy)
			if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
				t.Fatal(err)
			}
			if damage, ok := strings.CutPrefix(tc.name, "R-T12/"); ok {
				m.damageCache(t, damage, before)
			}
			if tc.action == "delay" {
				// Cancelling the wait must leave the old commit UNKNOWN.
				c.resume(t, proxy, true)
				c.resume(t, proxy, false)
			} else {
				c.resume(t, nil, false)
			}
			r, err := load.Read(m.file("run"))
			if err != nil || r.Identity != before.Identity || !slices.Equal(r.Tables, before.Tables) || r.AttemptID == before.AttemptID ||
				r.Status != "DATA_LOADED" || r.ReadyForCutover || r.CompletedChunks != 4 || r.LoadedRows != 5 || len(r.UnknownChunks) != 0 {
				t.Fatal("resume failed to reconstruct original run")
			}
			if got := kbSQL(t, d, fmt.Sprintf(`SELECT count(*),count(DISTINCT chunk_id),sum(row_qty),bool_and(completed AND claim_pid=final_pid AND claim_xid=final_xid),
    (SELECT count(*) FROM %[1]s."TABLE_RECEIPTS"),(SELECT count(*) FROM %[1]s."sale""25") FROM %[1]s."CHUNK_RECEIPTS";`, ns)); got != "4|4|5|t|2|5" {
				t.Fatal("ledger or native data mismatch", got)
			}
			m.kbReady(t)
		})
	}
}
