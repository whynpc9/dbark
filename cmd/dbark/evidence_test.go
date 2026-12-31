package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/testkit"
)

// The auditor controls a separate file. Never trust a path from a capture.
func (m *migration) attest(t *testing.T, level string) string {
	t.Helper()
	var proof map[string]any
	if err := json.Unmarshal([]byte(m.proof), &proof); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().UTC().Add(time.Hour)
	proof["format_version"], proof["level"], proof["audit_id"], proof["valid_until"] = 2, level, "NEVER_LOG-audit", expires
	data, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	m.proof = string(data)
	writeFile(t, m.file("freeze.json"), data)
	guid := m.db.SQL(t, `SELECT LOWER(CONVERT(varchar(36),database_guid)) FROM sys.database_recovery_status WHERE database_id=DB_ID('dbark8')`)
	audit, err := json.Marshal(map[string]any{
		"format_version": 1, "audit_id": proof["audit_id"], "epoch": proof["epoch"],
		"database_guid": strings.TrimSpace(guid), "continuous_since": proof["frozen_at"],
		"valid_until": expires, "state": "unchanged",
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, m.file("audit.json"), audit)
	if !strings.Contains(m.yaml, "audit_file:") {
		m.yaml = strings.Replace(m.yaml, "source: {", "source: {audit_file: audit.json, ", 1)
	}
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	return string(audit)
}

func TestCaptureSQLServerEvidence(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.Build(t, "dbark"), "", "")
	audit := m.attest(t, "frozen_writes")
	m.capture(t, "audited.json", 0)
	writeFile(t, m.file("audit.json"), []byte(strings.Replace(audit, "unchanged", "revoked", 1)))
	m.capture(t, "revoked.json", 3)
	var changed capture.Audit
	if json.Unmarshal([]byte(audit), &changed) != nil {
		t.Fatal("missing audit record")
	}
	changed.DatabaseGUID = "11111111-1234-1234-1234-123456789abc"
	modified, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, m.file("audit.json"), modified)
	m.capture(t, "wrong-identity.json", 7)
	if err := os.Remove(m.file("audit.json")); err != nil {
		t.Fatal(err)
	}
	m.capture(t, "missing-audit.json", 3)
	m.dir = t.TempDir()
	m.approveMode(t, "immutable_source")
	m.attest(t, "immutable_source")
	m.capture(t, "writable.json", 3)
	m.db.SQL(t, `ALTER DATABASE dbark8 SET READ_ONLY WITH ROLLBACK IMMEDIATE`)
	data := m.capture(t, "fixed.json", 0)
	if data.Epoch.Evidence.Level != "immutable_source" {
		t.Fatal("wrong replica evidence")
	}
	var h capture.Header
	if json.Unmarshal([]byte(m.cli(t, 0, m.exportArgs("sealed")...)), &h) != nil || h.Level != "immutable_source" {
		t.Fatal("wrong package evidence")
	}
	m.db.SQL(t, `ALTER DATABASE dbark8 SET READ_WRITE WITH ROLLBACK IMMEDIATE`)
	m.capture(t, "changed.json", 3)
	if out := m.cli(t, 0, m.exportArgs("sealed")...); !strings.Contains(out, h.CaptureHash) {
		t.Fatal("offline package depends on live copy")
	}
}

func TestCaptureSQLServerEvidenceDuringHeap(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dbarkfaults"), "", "")
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.heap19 (n int)
INSERT dbo.heap19 VALUES(1),(1),(2),(2),(3)`)
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "workers: 2", "workers: 1", 1)
	m.approve(t)
	audit := m.attest(t, "frozen_writes")
	var heap string
	for _, o := range m.plan.Tables() {
		if o.Name == "heap19" && o.Spool {
			heap = o.StableID
		}
	}
	if heap == "" {
		t.Fatal("no spool table")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, string(m.bin), m.exportArgs("partial")...)
	cmd.Dir = m.dir
	cmd.Env = append(append(os.Environ(), m.env...), "DBARK_TEST_POINT=wait_after_heap_block")
	var out bytes.Buffer
	cmd.Stdout = &out
	log, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	paused := false
	scan := bufio.NewScanner(log)
	for scan.Scan() {
		m.safe(t, scan.Text())
		if scan.Text() == "DBARK_PAUSED wait_after_heap_block" && !paused {
			paused = true
			writeFile(t, m.file("audit.json"), []byte(strings.Replace(audit, "unchanged", "revoked", 1)))
			if _, err := in.Write([]byte("g")); err != nil {
				t.Fatal(err)
			}
			in.Close()
		}
	}
	_ = cmd.Wait()
	if !paused || cmd.ProcessState.ExitCode() != 3 || out.Len() != 0 {
		t.Fatalf("revocation at heap boundary exited %d, paused %t", cmd.ProcessState.ExitCode(), paused)
	}
	if _, err := os.Stat(m.file("partial/" + heap + "-00000000.data")); err != nil {
		t.Fatal("missing first durable block")
	}
	for _, name := range []string{heap + "-00000001.data", "manifest.dbk"} {
		if _, err := os.Lstat(m.file("partial/" + name)); !os.IsNotExist(err) {
			t.Fatal("export proceeded after revocation", name)
		}
	}
}
