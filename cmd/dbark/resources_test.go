package main_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

func (m migration) captureBlocked(t *testing.T, reason string) {
	t.Helper()
	r := m.bin.RunIn(t, m.dir, m.env, "capture", "--plan", "approved/plan.json", "--expected-plan-hash", m.plan.PlanHash,
		"--freeze-evidence", "freeze.json", "--out", "refused.json")
	m.safe(t, r.Stdout+r.Stderr)
	if r.Code != 3 || !strings.Contains(r.Stderr, reason) || !strings.Contains(r.Stderr, "class=resource") {
		t.Fatalf("expected a resource refusal containing %q, got %+v", reason, r)
	}
	if _, err := os.Stat(m.file("refused.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published a partial capture")
	}
}

func TestCaptureSQLServerResourcesFileBudget(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dbarkfaults"), "", "")
	// At 96 MiB the inventory admits 49,152 files. The two heaps need
	// 49,149 blocks (including the empty table), two indexes and two
	// package documents. Each table alone would fit.
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.heap20 (id int NOT NULL)
INSERT dbo.heap20 SELECT TOP (49148) 1 FROM sys.all_objects a CROSS JOIN sys.all_objects b
CREATE TABLE dbo.empty_heap20 (id int NOT NULL)`)
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	m.yaml = strings.Replace(m.yaml, "chunk_target_rows: 2", "chunk_target_rows: 1, memory_budget_bytes: 100663296", 1)
	m.approve(t)
	args, dir := m.tableSpoolArgs("refused.json")
	for _, tc := range []struct {
		dir  string
		args []string
	}{{dir, args}, {m.file("refused"), m.exportArgs("refused")}} {
		refuse := func(before map[string]string) {
			t.Helper()
			r := m.bin.RunIn(t, m.dir, m.env, tc.args...)
			m.safe(t, r.Stdout+r.Stderr)
			if r.Code != 3 || r.Stdout != "" || !strings.Contains(r.Stderr, "package exceeds resource limits") || !strings.Contains(r.Stderr, "class=resource") {
				t.Fatalf("expected a package resource refusal, got %+v", r)
			}
			if !maps.Equal(before, exportFiles(t, tc.dir)) {
				t.Fatal("file limit failure changed the export")
			}
		}
		refuse(nil)
		// Begin under a larger allowance, then lower it before recovery.
		// The existing block must remain byte-for-byte unchanged.
		writeFile(t, m.file("migration.yaml"), []byte(strings.Replace(m.yaml, "100663296", "134217728", 1)))
		before := m.interruptExport(t, tc.dir, "after_heap_block", tc.args...)
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
		refuse(before)
	}
}

func TestCaptureSQLServerResources(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.Build(t, "dbark"), "", "")
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.payload20 (id int NOT NULL PRIMARY KEY, payload varbinary(4000))
INSERT INTO dbo.payload20 VALUES (1,CONVERT(varbinary(4000),REPLICATE('x',4000))),(2,CONVERT(varbinary(4000),REPLICATE('y',4000)))`)
	m.dir = t.TempDir()
	// Two 4104-byte owned rows fit one batch each. Flushing the first
	// batch cannot reset the cumulative 8208-byte transaction charge.
	m.yaml = strings.Replace(m.yaml, "batch_rows: 2", "batch_rows: 1, batch_bytes: 4104, chunk_max_bytes: 8207", 1)
	m.approve(t)
	m.captureBlocked(t, "chunk_max_bytes")
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "chunk_max_bytes: 8207", "chunk_max_bytes: 8208", 1)
	m.approve(t)
	m.capture(t, "ok.json", 0)
	for _, tc := range []struct{ limit, reason string }{
		{"max_value_bytes: 3999", "check=value_bytes"},
		{"max_row_bytes: 4007", "check=row_bytes"},
		{"memory_budget_bytes: 1048576", "memory_budget_bytes"},
		{"batch_bytes: 4103", "batch_bytes"},
	} {
		yaml := strings.Replace(m.yaml, "limits: {", "limits: {"+tc.limit+", ", 1)
		if strings.Contains(tc.limit, "batch_bytes") {
			yaml = strings.Replace(m.yaml, "batch_bytes: 4104", tc.limit, 1)
		}
		writeFile(t, m.file("migration.yaml"), []byte(yaml))
		m.captureBlocked(t, tc.reason)
	}
	writeFile(t, m.file("migration.yaml"), []byte(strings.Replace(m.yaml, "chunk_max_bytes: 8208", "chunk_max_bytes: 9000", 1)))
	m.captureBlocked(t, "Replan")
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))

	// Prove the declaration check precedes even a source dial. These NULL
	// columns cost very little on disk but the driver might prefetch them all.
	var columns strings.Builder
	for i := range 80 {
		fmt.Fprintf(&columns, ", c%d varchar(8000) NULL", i)
	}
	m.db.SQL(t, "USE dbark8; CREATE TABLE dbo.prefetch20 (id int PRIMARY KEY"+columns.String()+"); INSERT dbo.prefetch20(id) VALUES(1)")
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "limits: {", "limits: {memory_budget_bytes: 134217728, ", 1)
	m.approve(t)
	offline := *m
	offline.env = []string{"SRC8=invalid", m.env[1]}
	offline.captureBlocked(t, "memory_budget_bytes")
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.lob20(id int PRIMARY KEY, data varbinary(max))
INSERT INTO dbo.lob20 VALUES(1, CONVERT(varbinary(max),REPLICATE(CONVERT(varchar(max),'x'),33554432)))`)
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "new.json")
	m.cli(t, 3, "plan", "--config", "migration.yaml", "--inventory", "new.json", "--out", "unsafe")
	if !strings.Contains(readFile(t, m.file("unsafe/plan.json")), "column_2_lob_whole_value_unbounded") {
		t.Fatal("whole-value MAX read was not explicitly refused by planning")
	}
}
