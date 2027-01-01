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
	dmPressure(t, m, db, dsn)
}

func TestPostgresDM8Backpressure(t *testing.T) {
	f, d := pgToDM8(t)
	f.db.SQL(t, `CREATE TABLE src.wide20(id int PRIMARY KEY,payload varchar(7168) NOT NULL);
 INSERT INTO src.wide20 SELECT i,repeat('x',7168) FROM generate_series(1,16384) i;
 GRANT SELECT ON src.wide20 TO reader25;`)
	// An unrelated unbounded bytea needs the full guarded source
	// frame even if all the current values happen to be small.
	m := f.migration(t)
	m.yaml = strings.Replace(m.yaml, "workers: 1", "workers: 2, memory_budget_bytes: 100663296", 1)
	m.crossApprove(t, m.crossInspect(t))
	m.capture(t, "refused.json", 3)
	if _, err := os.Stat(m.file("refused.json")); !os.IsNotExist(err) {
		t.Fatal("memory refusal published an approval")
	}
	f.db.SQL(t, `ALTER TABLE src."order""line]s" DROP COLUMN bin;`)
	dmPressure(t, f.migration(t), d, f.dsn)
}

func dmPressure(t *testing.T, m *migration, db testkit.DM8, dsn string) {
	t.Helper()
	const budget = 96 << 20
	m.dir = t.TempDir()
	if m.db.Kind == "sqlserver" {
		m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	} else {
		m.yaml = strings.Replace(m.yaml, "workers: 1, batch_rows: 1", "workers: 2, batch_rows: 2", 1)
	}
	m.yaml = strings.Replace(m.yaml, "chunk_target_rows: 2, workers: 2, batch_rows: 2",
		fmt.Sprintf("chunk_target_rows: 4096, chunk_max_bytes: 33554432, workers: 2, batch_rows: 64, batch_bytes: 32768, memory_budget_bytes: %d", budget), 1)
	if m.db.Kind == "postgresql" {
		m.crossApprove(t, m.crossInspect(t))
	} else {
		m.approve(t)
	}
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
	m.checkBackpressure(t, p, budget)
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
