//go:build dm8

package main_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestPostgresDM8Spool(t *testing.T) {
	f, d := pgToDM8(t)
	f.db.SQL(t, `DROP TABLE src."order""line]s",src.empty8;
 CREATE TABLE src.heap29(n integer,memo varchar(40));
 INSERT INTO src.heap29 VALUES (4,'NEVER_LOG'),(4,'NEVER_LOG'),(NULL,NULL),(NULL,NULL),(8,'');
 GRANT SELECT ON src.heap29 TO reader25;`)
	fault := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	for i, id := range []string{"R-T15", "R-T16", "R-T17"} {
		t.Run(id, func(t *testing.T) {
			proxy, err := faultproxy.Start(t.Context(), d.Address)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			// A table receipt is committed by the original controller.
			// Route only that connection through the relay.
			dsn, ca, next := d.GatewayWithProxy(t, proxy)
			local := f
			local.dsn, local.ca = dsn, ca
			ns := fmt.Sprintf("DBARK_HEAP29_%d", i)
			m, addr := dmIsolated(t, d, local.migration(t), ns)
			chunks := m.captureSpool(t, fault, id == "R-T15")
			c := interruptedChunk{migration: m}
			var before load.Run
			table := ns + `."heap29"`
			assertReceipt := func(rows, blocks, receipts int) {
				t.Helper()
				d.AssertSQL(t, fmt.Sprintf(`(SELECT COUNT(*) FROM %s)=%d
AND (SELECT COUNT(*) FROM %s.CHUNK_RECEIPTS WHERE COMPLETED=1)=%d
AND (SELECT COUNT(*) FROM %s.TABLE_RECEIPTS)=%d`, table, rows, ns, blocks, ns, receipts))
			}
			switch id {
			case "R-T15":
				c.chunk = chunks[1].ID
				c.visible = func(t *testing.T, committed bool) { assertReceipt(2, 1, 0) }
				// Interrupt between immutable blocks without inventing a
				// source-side resume cursor for the underlying heap.
				worker, err := faultproxy.Start(t.Context(), addr)
				if err != nil {
					t.Fatal(err)
				}
				defer worker.Close()
				before = c.disrupt(t, fault, "after_claim", "kill", worker)
			case "R-T16", "R-T17":
				point := "dm_before_table_receipt"
				if id == "R-T17" {
					point = "dm_before_table_commit"
					next()
				}
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				p := c.pauseChunk(t, ctx, fault, point, proxy)
				before = p.before
				assertReceipt(5, 3, 0)
				if id == "R-T16" {
					if err := p.cmd.Process.Kill(); err != nil {
						t.Fatal(err)
					}
					if err := p.cmd.Wait(); err == nil || p.cmd.ProcessState.Exited() {
						t.Fatal("expected process death")
					}
					assertReceipt(5, 3, 0)
				} else {
					if err := proxy.Arm(); err != nil {
						t.Fatal(err)
					}
					p.proceed(t, m, 5)
					if !proxy.Dropped() {
						t.Fatal("table COMMIT reply not dropped")
					}
					assertReceipt(5, 3, 1)
				}
			}
			m.planForResume(t)
			c.resume(t, nil, false)
			after, err := load.Read(m.file("run"))
			if err != nil || before.Identity != after.Identity || !slices.Equal(before.Tables, after.Tables) || len(after.UnknownChunks) > 0 || after.Status != "DATA_LOADED" {
				t.Fatal("changed heap identity", err)
			}
			assertReceipt(5, 3, 1)
			m.cli(t, 0, "verify", "--run-dir", "run")
			if !m.liveStatus(t).ReadyForCutover {
				t.Fatal("missing full verification")
			}
			if id == "R-T17" {
				t.Run("multiplicity", func(t *testing.T) {
					edit := func(sql string, code int) {
						t.Helper()
						d.Admin(t, sql+"\nCOMMIT;")
						m.cli(t, code, "verify", "--run-dir", "run")
					}
					edit("INSERT INTO "+table+" VALUES(4,'NEVER_LOG');", 6)
					edit("DELETE FROM "+table+` WHERE "n"=4;
INSERT INTO `+table+" VALUES(4,'NEVER_LOG');", 6)
					edit("INSERT INTO "+table+" VALUES(NULL,NULL);", 6)
					edit("DELETE FROM "+table+` WHERE "n" IS NULL;
INSERT INTO `+table+` VALUES(NULL,NULL),(NULL,NULL),(4,'NEVER_LOG');`, 0)
				})
			}
			m.scanPilot(t)
		})
	}
}
