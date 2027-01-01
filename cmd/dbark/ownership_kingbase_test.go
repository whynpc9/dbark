//go:build kingbasees

package main_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/testkit"
)

func kbRelay(t *testing.T, d testkit.SQLTarget) *faultproxy.Proxy {
	t.Helper()
	p, err := faultproxy.Start(t.Context(), d.Address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestKingbaseStandby(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires an isolated PostgreSQL and KingbaseES pair")
	}
	db := pgSource25(t)
	d := testkit.StartKingbasePrimary(t)
	m := pgMigration(t, db, testkit.BuildTagged(t, "dbark", "kingbasees"), "dbark_probe", d.URL(), d.CAFile)
	m.pgApprove(t)
	c := kbInterrupted(t, d, m)
	c.disrupt(t, testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults"), "after_claim", "kill", kbRelay(t, d))
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	replica := d.StaleStandby(t)
	const identity = `SELECT system_identifier FROM pg_control_system();
 SELECT run_id,identity_hash,catalog_hash FROM dbark_probe."MIGRATION_JOBS";`
	if kbSQL(t, d, identity) != kbSQL(t, replica, identity) {
		t.Fatal("different source of receipts")
	}
	// Finish on the primary. The disconnected hot standby still sees
	// an eligible LOADING job, including the original committed prefix.
	c.resume(t, nil, false)
	const ledger = `SELECT job_state,(SELECT sum(row_qty) FROM dbark_probe."CHUNK_RECEIPTS") FROM dbark_probe."MIGRATION_JOBS";`
	if kbSQL(t, replica, ledger) != "LOADING|2" || kbSQL(t, d, ledger) != "DATA_LOADED|5" {
		t.Fatal("stale receipt not demonstrated")
	}
	other := *m
	other.env = slices.Clone(m.env)
	other.env[1] = strings.Replace(other.env[1], d.Address, replica.Address, 1)
	other.cli(t, 3, "status", "--run-dir", "run")
	other.cli(t, 3, "resume", "--run-dir", "run")
	m.kbReady(t)
}

func (m migration) planForResume(t *testing.T) {
	t.Helper()
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
}

func (p pausedChunk) proceed(t *testing.T, m *migration, code int) {
	t.Helper()
	if _, err := p.stdin.Write([]byte("g")); err != nil {
		t.Fatal(err)
	}
	p.stdin.Close()
	for p.scan.Scan() {
		m.safe(t, p.scan.Text())
	}
	if err := p.scan.Err(); err != nil {
		t.Fatal(err)
	}
	_ = p.cmd.Wait()
	m.safe(t, p.out.String())
	if got := p.cmd.ProcessState.ExitCode(); got != code {
		t.Fatalf("interrupted writer exit %d, want %d", got, code)
	}
}

func TestKingbaseOwnership(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and KingbaseES")
	}
	db := pgSource25(t)
	d := testkit.StartSQLTarget(t, "kingbasees")
	bin := testkit.BuildTagged(t, "dbark", "kingbasees")
	fault := testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults")
	for i, scenario := range []string{"R-T09", "R-T10", "R-T11", "R-T18", "R-T19"} {
		t.Run(scenario, func(t *testing.T) {
			ns := fmt.Sprintf("dbark_control28_%d", i)
			m := kbIsolated(t, db, d, bin, ns)
			c := kbInterrupted(t, d, m)
			proxy := kbRelay(t, d)
			switch scenario {
			case "R-T09":
				c.disrupt(t, fault, "after_claim", "compete", proxy)
			case "R-T10":
				c.disrupt(t, fault, "after_claim", "kill", proxy)
				// Attempt a fresh load after the original process and
				// its advisory locks have gone away.
				m.cli(t, 3, m.applyArgs("other")...)
				if _, err := os.Stat(m.file("other/run.json")); !os.IsNotExist(err) {
					t.Fatal("second job took ownership")
				}
			case "R-T11":
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				child := c.pauseChunk(t, ctx, fault, "after_claim", proxy)
				// Only terminate the backend holding both session locks.
				// The writer is another connection with a live transaction.
				if kbSQL(t, d, fmt.Sprintf(`SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND classid='%[1]s'::regnamespace::oid AND objid=3 AND mode='ShareLock' AND granted;
SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype='advisory' AND classid='%[1]s'::regnamespace::oid AND objid IN(1,2) AND granted GROUP BY pid HAVING count(*)=2;`, ns)) != "1\nt" {
					t.Fatal("missing independent controller and writer")
				}
				child.proceed(t, m, 5)
				if s := m.status(t); s.Cache == nil || s.Cache.Status != "RECOVERY_REQUIRED" {
					t.Fatal("control loss was not reported")
				}
			case "R-T18", "R-T19":
				c.disrupt(t, fault, "after_claim", "kill", proxy)
				m.planForResume(t)
				if scenario == "R-T18" {
					writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, `"writes_stopped":true`, `"writes_stopped":false`, 1)))
					m.cli(t, 3, "resume", "--run-dir", "run")
					writeFile(t, m.file("freeze.json"), []byte(m.proof))
				} else {
					const facts = `SELECT count(*),max(id) FROM src."sale""25";`
					before := db.SQL(t, facts)
					db.SQL(t, `UPDATE src."sale""25" SET qty=42 WHERE id=0;`)
					if db.SQL(t, facts) != before {
						t.Fatal("count or max changed")
					}
					m.cli(t, 7, "resume", "--run-dir", "run")
					db.SQL(t, `UPDATE src."sale""25" SET qty=1 WHERE id=0;`)
				}
				if _, err := os.Stat(m.file("run/source-interrupted")); err != nil {
					t.Fatal("missing continuity marker", err)
				}
				m.cli(t, 3, "resume", "--run-dir", "run")
				c.visible(t, false)
				return
			}
			c.visible(t, false)
			m.planForResume(t)
			c.resume(t, nil, false)
			m.kbReady(t)
		})
	}
}
