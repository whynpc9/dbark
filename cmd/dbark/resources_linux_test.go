//go:build dm8 && linux

package main_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

// V08. Send more data than the entire process allowance through a real
// source and destination while one claimed transaction stops consuming.
func TestResourcesSQLServerDM8Backpressure(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-resources")
	}
	db := testkit.StartDM8(t)
	dsn, ca := db.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.wide20 (id int PRIMARY KEY,payload varbinary(7168) NOT NULL)
INSERT dbo.wide20
SELECT TOP (16384) ROW_NUMBER() OVER(ORDER BY (SELECT NULL)),CONVERT(varbinary(7168),REPLICATE('x',7168))
FROM sys.all_objects AS a CROSS JOIN sys.all_objects AS b`)
	const budget = 96 << 20
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	m.yaml = strings.Replace(m.yaml, "chunk_target_rows: 2, workers: 2, batch_rows: 2",
		fmt.Sprintf("chunk_target_rows: 4096, chunk_max_bytes: 33554432, workers: 2, batch_rows: 64, batch_bytes: 32768, memory_budget_bytes: %d", budget), 1)
	m.approve(t)
	sealed := m.capture(t, "capture.json", 0)
	c := recoveryCase{migration: m, db8: db, sealed: sealed, user: "DBARK_PROBE"}
	for _, table := range sealed.Tables {
		if table.Rows == 16384 && len(table.Chunks) == 4 {
			c.chunk = table.Chunks[0].ID
		}
	}
	if c.chunk == "" {
		t.Fatal("batch byte cap split a transaction range")
	}
	// Tightening the local batch after capture must fail before DDL or
	// a first committed chunk, even if the wide table would be loaded last.
	tight := strings.Replace(m.yaml, "batch_bytes: 32768", "batch_bytes: 7271", 1)
	writeFile(t, m.file("migration.yaml"), []byte(tight))
	m.cli(t, 3, m.applyArgs("refused")...)
	if _, err := os.Stat(m.file("refused")); !os.IsNotExist(err) {
		t.Fatal("write began with an impossible batch size")
	}
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test gateway")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	proxy, err := faultproxy.Start(ctx, u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	p := c.pauseChunk(t, ctx, testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults"), "slow_append", proxy)
	if r := p.before.Resources; r == nil || r.MemoryBytes != budget || r.ReservedBytes > budget || r.PrefetchBytes == 0 || p.before.Workers != 2 {
		t.Fatal("missing process reservation", r)
	}
	// Keep the first cursor pinned and let the other worker finish a
	// different chunk. The first claim must still be invisible.
	db.WaitSQL(t, `(SELECT COUNT(*) FROM "DBARK_PROBE".CHUNK_RECEIPTS WHERE ROW_QTY=4096 AND COMPLETED=1)>0`, 30*time.Second)
	// Independently observe the child's high-water mark under pressure.
	// wait4's Maxrss can include the test runner's memory before exec.
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", p.cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	var pausedKiB int64
	for line := range strings.Lines(string(status)) {
		if strings.HasPrefix(line, "VmHWM:") {
			if _, err := fmt.Sscanf(line, "VmHWM: %d kB", &pausedKiB); err != nil {
				t.Fatal(err)
			}
		}
	}
	paused := pausedKiB * 1024
	if paused <= 0 || paused > budget {
		t.Fatalf("child RSS under backpressure = %d", paused)
	}
	if _, err := p.stdin.Write([]byte("g")); err != nil {
		t.Fatal(err)
	}
	p.stdin.Close()
	var batches int
	var heap, rss int64
	for p.scan.Scan() {
		line := p.scan.Text()
		m.safe(t, line)
		if strings.HasPrefix(line, "DBARK_BATCH ") {
			if line != "DBARK_BATCH 4" {
				t.Fatal("unexpected append size", line)
			}
			batches++
		}
		if strings.HasPrefix(line, "resources ") {
			if _, err := fmt.Sscanf(line, "resources sampled_heap_peak_bytes=%d peak_rss_bytes=%d", &heap, &rss); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := p.scan.Err(); err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Wait(); err != nil {
		t.Fatal(err, p.out.String())
	}
	m.safe(t, p.out.String())
	t.Logf("rows=16384 bytes=%d batch_calls_in_one_chunk=%d memory_budget=%d reserved=%d sampled_heap_peak=%d reported_rss=%d paused_rss=%d", 16384*7168, batches, budget, p.before.Resources.ReservedBytes, heap, rss, paused)
	if batches != 1024 || heap <= 0 || heap > budget || rss <= 0 || rss > budget {
		t.Fatal("unexpected delivery or resource use")
	}
	run, err := load.Read(m.file("run"))
	if err != nil || run.LoadedRows != 16389 || run.CompletedChunks != 6 {
		t.Fatal("transaction receipt count changed", run.CompletedChunks, run.LoadedRows, err)
	}
	// LENGTH of VARBINARY counts hex digits on this build.
	db.AssertSQL(t, `(SELECT COUNT(*) FROM "DBARK_PROBE"."wide20" WHERE LENGTHB("payload")=7168)=16384`)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.verify(t, 0)
}
