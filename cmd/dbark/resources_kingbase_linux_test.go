//go:build kingbasees && linux

package main_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Stop a writer after it has been handed a batch. The other worker can
// finish all remaining ranges while the first still owns its source cursor.
func TestKingbaseBackpressure(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and KingbaseES")
	}
	db := pgSource25(t)
	db.SQL(t, `DROP TABLE src.empty25,src."sale""25";
 CREATE TABLE src.wide28(id int PRIMARY KEY, memo varchar(7168) NOT NULL);
 INSERT INTO src.wide28 SELECT i, repeat('x',7168) FROM generate_series(1,16384) i;
 GRANT SELECT ON src.wide28 TO reader25;`)
	d := testkit.StartSQLTarget(t, "kingbasees")
	m := pgMigration(t, db, testkit.BuildTagged(t, "dbark", "kingbasees"), "dbark_probe", d.URL(), d.CAFile)
	kbPressure(t, m, d)
}

func TestSQLServerKingbaseBackpressure(t *testing.T) {
	f, d := sqlToKingbase(t)
	f.db.SQL(t, `USE dbark8
 DROP TABLE dbo.empty25,dbo.[sale"25]
 CREATE TABLE dbo.wide28 (id int PRIMARY KEY, memo varbinary(7168) NOT NULL)
 INSERT dbo.wide28 SELECT TOP (16384) ROW_NUMBER() OVER(ORDER BY (SELECT NULL)),CONVERT(varbinary(7168),REPLICATE('x',7168))
 FROM sys.all_objects a CROSS JOIN sys.all_objects b`)
	kbPressure(t, f.migration(t), d)
}

func kbPressure(t *testing.T, m *migration, d testkit.SQLTarget) {
	t.Helper()
	const budget = 96 << 20
	m.yaml = strings.Replace(m.yaml, "chunk_target_rows: 2, workers: 1, batch_rows: 1", fmt.Sprintf("chunk_target_rows: 4096, chunk_max_bytes: 33554432, workers: 2, batch_rows: 64, batch_bytes: 32768, memory_budget_bytes: %d", budget), 1)
	if m.db.Kind == "sqlserver" {
		m.crossApprove(t, m.crossInspect(t))
	} else {
		m.pgInspectAll(t)
		m.plan = m.pgPlan(t, "approved", 0)
	}
	sealed := m.capture(t, "capture.json", 0)
	if len(sealed.Tables) != 1 || sealed.Tables[0].Rows != 16384 || len(sealed.Tables[0].Chunks) != 4 {
		t.Fatal("byte limit changed transaction boundaries")
	}
	for _, tight := range []string{
		strings.Replace(m.yaml, "batch_bytes: 32768", "batch_bytes: 7168", 1),
		strings.Replace(m.yaml, fmt.Sprint(budget), "33554432", 1),
	} {
		writeFile(t, m.file("migration.yaml"), []byte(tight))
		m.cli(t, 3, m.applyArgs("refused")...)
		if _, err := os.Stat(m.file("refused")); !os.IsNotExist(err) {
			t.Fatal("loaded despite inadequate local budget")
		}
	}
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	c := interruptedChunk{migration: m, chunk: sealed.Tables[0].Chunks[0].ID}
	p := c.pauseChunk(t, ctx, testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults"), "slow_append", kbRelay(t, d))
	if r := p.before.Resources; r == nil || r.MemoryBytes != budget || r.ReservedBytes > budget || r.PrefetchBytes == 0 || p.before.Workers != 2 {
		t.Fatal("missing admission control", r)
	}
	until := time.Now().Add(90 * time.Second)
	for {
		got := kbSQL(t, d, `SELECT count(*),coalesce(sum(row_qty),0),count(*) FILTER(WHERE chunk_id='`+c.chunk+`') FROM dbark_probe."CHUNK_RECEIPTS";`)
		if got == "3|12288|0" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("second worker did not progress independently", got)
		}
		time.Sleep(200 * time.Millisecond)
	}
	m.checkBackpressure(t, p, budget)
	run, err := load.Read(m.file("run"))
	if err != nil || run.CompletedChunks != 4 || run.LoadedRows != 16384 || kbSQL(t, d, "SELECT count(*) FROM dbark_probe.wide28 WHERE octet_length(memo)=7168;") != "16384" {
		t.Fatal("missing full-width rows", err)
	}
	m.planForResume(t)
	m.verify(t, 0)
}
