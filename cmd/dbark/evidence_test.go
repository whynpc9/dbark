package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/faultproxy"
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

func prepareEvidenceExport(t *testing.T) (*migration, string) {
	t.Helper()
	m := prepareSpoolExport(t)
	return m, m.attest(t, "frozen_writes")
}

func prepareSpoolExport(t *testing.T) *migration {
	t.Helper()
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dbarkfaults"), "", "")
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.key19 (id int NOT NULL PRIMARY KEY, n int)
INSERT dbo.key19 VALUES(1,1),(2,2),(3,3),(4,4),(5,5)
CREATE TABLE dbo.heap19 (n int, fixed nchar(4), payload varbinary(8000))
INSERT dbo.heap19(n) VALUES(1),(1),(2),(2),(3)`)
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	m.approve(t)
	return m
}

func (m migration) interruptExport(t *testing.T, dir, point string, args ...string) map[string]string {
	t.Helper()
	m.env = append(slices.Clone(m.env), "DBARK_TEST_POINT="+point)
	if m.cli(t, 99, args...) != "" {
		t.Fatal("interrupted export returned an approval")
	}
	before := exportFiles(t, dir)
	sealed := before["manifest.dbk"] != ""
	if before["start.dbk"] == "" || sealed != (point == "after_package_seal") || len(before) < 2 {
		t.Fatal("unexpected export contents at", point)
	}
	return before
}

func TestCaptureSQLServerEvidenceSealedSpool(t *testing.T) {
	base := prepareSpoolExport(t)
	for _, tc := range []struct {
		name                 string
		audited, recoverable bool
	}{
		{name: "disconnect"},
		{name: "schema"},
		{name: "source_database"},
		{name: "withdrawn_freeze"},
		{name: "audit", audited: true},
		{name: "concurrent", audited: true},
		{name: "audited_disconnect", audited: true, recoverable: true},
		{name: "authentication", audited: true, recoverable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := *base
			var audit string
			if tc.audited {
				audit = m.attest(t, "frozen_writes")
				t.Cleanup(func() {
					writeFile(t, base.file("migration.yaml"), []byte(base.yaml))
					writeFile(t, base.file("freeze.json"), []byte(base.proof))
				})
			}
			out := "sealed-" + tc.name + ".json"
			args, dir := m.tableSpoolArgs(out)
			before := m.interruptExport(t, dir, "after_package_seal", args...)
			restore := func() {
				writeFile(t, m.file("freeze.json"), []byte(m.proof))
				if audit != "" {
					writeFile(t, m.file("audit.json"), []byte(audit))
				}
			}
			t.Cleanup(restore)
			revoke := func() {
				writeFile(t, m.file("audit.json"), []byte(strings.Replace(audit, "unchanged", "revoked", 1)))
			}
			switch tc.name {
			case "disconnect", "audited_disconnect":
				m.dropStartupResponse(t, "connect", tc.audited, args...)
			case "schema":
				m.rejectSchemaDrift(t, args...)
			case "source_database":
				bad := m
				bad.env = []string{strings.Replace(m.env[0], "database=dbark8", "database=master", 1), m.env[1]}
				bad.cli(t, 7, args...)
			case "withdrawn_freeze":
				writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, `"writes_stopped":true`, `"writes_stopped":false`, 1)))
				m.cli(t, 3, args...)
			case "audit":
				revoke()
				m.cli(t, 3, args...)
			case "concurrent":
				// Only the second recovery sees the revoked file. Its marker
				// must also stop the first recovery from publishing.
				m.failAtSourceCheckpoint(t, "before_discovery", func() {
					revoke()
					m.cli(t, 3, args...)
					restore()
				}, args...)
			case "authentication":
				// Until the seal and output binding are authenticated, a bad
				// audit cannot authorize a marker in this directory.
				revoke()
				bad := m
				bad.env = append(slices.Clone(m.env), "KEY8="+base64.StdEncoding.EncodeToString(make([]byte, 32)))
				bad.cli(t, 7, args...)
				for name := range before {
					if name == "manifest.dbk" || strings.HasSuffix(name, ".data") {
						path := filepath.Join(dir, name)
						original := readFile(t, path)
						writeFile(t, path, []byte("truncated"))
						m.cli(t, 7, args...)
						writeFile(t, path, []byte(original))
					}
				}
				other, moved := m.tableSpoolArgs("different.json")
				if err := os.Rename(dir, moved); err != nil {
					t.Fatal(err)
				}
				m.cli(t, 7, other...)
				if err := os.Rename(moved, dir); err != nil {
					t.Fatal(err)
				}
			}
			restore()
			if tc.recoverable {
				m.capture(t, out, 0)
			} else {
				if m.cli(t, 3, args...) != "" {
					t.Fatal("issued approval after continuity loss")
				}
				if _, err := os.Lstat(m.file(out)); !os.IsNotExist(err) {
					t.Fatal("published external capture after continuity loss")
				}
			}
			after := exportFiles(t, dir)
			if !tc.recoverable {
				if after["source-interrupted"] == "" {
					t.Fatal("missing durable interruption record")
				}
				delete(after, "source-interrupted")
			}
			if !maps.Equal(before, after) {
				t.Fatal("recovery changed the sealed spool")
			}
		})
	}
}

func (m migration) tableSpoolArgs(out string) ([]string, string) {
	args := m.exportArgs("")
	dir := m.file("scratch/tables-" + artifact.SHA256([]byte(m.file(out))))
	return append(args[:len(args)-2], "--out", out), dir
}

// Restore the exact approved catalog before trying the same command again.
func (m migration) rejectSchemaDrift(t *testing.T, args ...string) {
	t.Helper()
	m.db.SQL(t, "USE dbark8\nALTER TABLE dbo.empty8 ADD drift19 int")
	defer m.db.SQL(t, "USE dbark8\nALTER TABLE dbo.empty8 DROP COLUMN drift19")
	m.cli(t, 7, args...)
}

func TestCaptureSQLServerEvidenceExportStartup(t *testing.T) {
	m, audit := prepareEvidenceExport(t)
	for _, name := range []string{"schema", "spool_schema"} {
		t.Run(name, func(t *testing.T) {
			args, dir := m.exportArgs(name), m.file(name)
			point := "after_keyed_block"
			if name == "spool_schema" {
				args, dir = m.tableSpoolArgs("schema.json")
				point = "after_heap_block"
			}
			before := m.interruptExport(t, dir, point, args...)
			m.rejectSchemaDrift(t, args...)
			m.cli(t, 3, args...)
			after := exportFiles(t, dir)
			if after["source-interrupted"] == "" {
				t.Fatal("missing durable schema interruption record")
			}
			delete(after, "source-interrupted")
			if !maps.Equal(before, after) {
				t.Fatal("schema rejection advanced the interrupted export")
			}
		})
	}
	t.Run("local_settings", func(t *testing.T) {
		args, dir := m.exportArgs("local"), m.file("local")
		before := m.interruptExport(t, dir, "after_keyed_block", args...)
		for _, change := range [][2]string{
			{"schemas: [dbo]", "schemas: [other]"},
			{"schemas: [dbo]", "schemas: [dbo], expected_objects: []"},
			{"chunk_target_rows: 2", "chunk_target_rows: 3"},
			{"profile_file: '", "profile_file: 'missing"},
		} {
			other := strings.Replace(m.yaml, change[0], change[1], 1)
			writeFile(t, m.file("other.yaml"), []byte(other))
			m.cli(t, 7, append(args, "--config", "other.yaml")...)
			if !maps.Equal(before, exportFiles(t, dir)) {
				t.Fatalf("local change to %q modified the export", change[0])
			}
		}
		m.cli(t, 0, args...)
	})
	for _, scenario := range []string{"audit", "withdrawn_freeze", "source_database", "table_spool", "unauthenticated"} {
		t.Run(scenario, func(t *testing.T) {
			dir := m.file(scenario)
			args := m.exportArgs(scenario)
			point := "after_keyed_block"
			if scenario == "table_spool" {
				point = "after_heap_block"
				args, dir = m.tableSpoolArgs("capture.json")
			}
			before := m.interruptExport(t, dir, point, args...)
			file := func(name string) string { return filepath.Join(dir, name) }
			t.Cleanup(func() {
				writeFile(t, m.file("freeze.json"), []byte(m.proof))
				writeFile(t, m.file("audit.json"), []byte(audit))
			})
			bad := *m
			code := 3
			switch scenario {
			case "source_database":
				code = 7
				bad.env = []string{strings.Replace(m.env[0], "database=dbark8", "database=master", 1), m.env[1]}
			case "withdrawn_freeze":
				writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, `"writes_stopped":true`, `"writes_stopped":false`, 1)))
			default:
				writeFile(t, m.file("audit.json"), []byte(strings.Replace(audit, "unchanged", "revoked", 1)))
			}
			if scenario == "table_spool" {
				// A valid start from a different mode cannot authorize a write.
				m.cli(t, 7, m.exportArgs(dir)...)
				if !maps.Equal(before, exportFiles(t, dir)) {
					t.Fatal("package invocation modified a table spool")
				}
			}
			if scenario == "unauthenticated" {
				// Without a matching authenticated start there is no authority
				// to record the revocation against this export.
				bad.env = append(slices.Clone(m.env), "KEY8="+base64.StdEncoding.EncodeToString(make([]byte, 32)))
				bad.cli(t, 7, args...)
				start := readFile(t, file("start.dbk"))
				writeFile(t, file("start.dbk"), []byte("truncated"))
				m.cli(t, 7, args...)
				writeFile(t, file("start.dbk"), []byte(start))
				if !maps.Equal(before, exportFiles(t, dir)) {
					t.Fatal("failed authentication changed the export")
				}
				writeFile(t, m.file("audit.json"), []byte(audit))
				m.cli(t, 0, args...)
				return
			}
			bad.cli(t, code, args...)
			writeFile(t, m.file("freeze.json"), []byte(m.proof))
			writeFile(t, m.file("audit.json"), []byte(audit))
			if m.cli(t, 3, args...) != "" {
				t.Fatal("published an approval after a continuity failure")
			}
			after := exportFiles(t, dir)
			if after["source-interrupted"] == "" {
				t.Fatal("missing durable interruption record")
			}
			delete(after, "source-interrupted")
			if !maps.Equal(before, after) {
				t.Fatal("rejected startup rewrote or sealed the incomplete export")
			}
		})
	}
}

// SQL Server accepts this supplementary character in NCHAR(4). Its padded
// value no longer satisfies the approved target's fixed-width contract.
func (m migration) invalidFixedValue(t *testing.T, heap bool, check func()) {
	t.Helper()
	if heap {
		m.db.SQL(t, "UPDATE dbark8.dbo.heap19 SET fixed=N'🧪' WHERE n=3")
		defer m.db.SQL(t, "UPDATE dbark8.dbo.heap19 SET fixed=NULL WHERE n=3")
	} else {
		m.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET nfixed=N'🧪' WHERE [a]]b]=0`)
		defer m.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET nfixed=NULL WHERE [a]]b]=0`)
	}
	check()
}

func TestCaptureSQLServerEvidenceDecode(t *testing.T) {
	m, _ := prepareEvidenceExport(t)
	for _, name := range []string{"keyed", "heap", "spool"} {
		t.Run(name, func(t *testing.T) {
			args, dir := m.exportArgs(name), m.file(name)
			point := "after_heap_block"
			if name == "keyed" {
				point = "after_keyed_block"
			} else if name == "spool" {
				args, dir = m.tableSpoolArgs("capture.json")
			}
			m.interruptExport(t, dir, point, args...)
			m.invalidFixedValue(t, name != "keyed", func() { m.cli(t, 3, args...) })
			failed := exportFiles(t, dir)
			if failed["source-interrupted"] == "" || failed["manifest.dbk"] != "" {
				t.Fatal("unrepresentable source change did not invalidate the export")
			}
			if m.cli(t, 3, args...) != "" || !maps.Equal(failed, exportFiles(t, dir)) {
				t.Fatal("restoring the source allowed a rejected export to advance")
			}
		})
	}
	t.Run("initial_preflight", func(t *testing.T) {
		args := m.exportArgs("initial")
		m.invalidFixedValue(t, false, func() { m.cli(t, 3, args...) })
		m.cli(t, 0, args...)
	})
	t.Run("target_limit", func(t *testing.T) {
		args, dir := m.exportArgs("wide"), m.file("wide")
		m.interruptExport(t, dir, "after_heap_block", args...)
		func() {
			m.db.SQL(t, "UPDATE dbark8.dbo.heap19 SET payload=CONVERT(varbinary(8000),REPLICATE('Z',7900)) WHERE n=3")
			defer m.db.SQL(t, "UPDATE dbark8.dbo.heap19 SET payload=NULL WHERE n=3")
			m.cli(t, 3, args...)
		}()
		if exportFiles(t, dir)["source-interrupted"] == "" {
			t.Fatal("source value exceeded the approved inline size without invalidating the export")
		}
		m.cli(t, 3, args...)
	})
	t.Run("local_limit", func(t *testing.T) {
		args, dir := m.exportArgs("limit"), m.file("limit")
		m.interruptExport(t, dir, "after_keyed_block", args...)
		tight := strings.Replace(m.yaml, "limits: {", "limits: {max_value_bytes: 1, ", 1)
		writeFile(t, m.file("tight.yaml"), []byte(tight))
		out := m.bin.RunIn(t, m.dir, m.env, append(args, "--config", "tight.yaml")...)
		m.safe(t, out.Stdout+out.Stderr)
		if out.Code != 3 || !strings.Contains(out.Stderr, "check=value_bytes") {
			t.Fatal("expected the local value budget to reject a row", out)
		}
		if exportFiles(t, dir)["source-interrupted"] != "" {
			t.Fatal("a local value budget was mistaken for a source change")
		}
		m.cli(t, 0, args...)
	})
}

func TestCaptureSQLServerEvidenceExportBlocks(t *testing.T) {
	m, _ := prepareEvidenceExport(t)
	// The audit remains valid. Change the last, still unwritten range or
	// the heap cursor's input after the authenticated initial scan.
	for _, tc := range []struct{ name, point, change, restore string }{
		{"key_value", "after_keyed_block", "UPDATE dbo.key19 SET n=99 WHERE id=5", "UPDATE dbo.key19 SET n=5 WHERE id=5"},
		{"key_short", "after_keyed_block", "DELETE dbo.key19 WHERE id=5", "INSERT dbo.key19 VALUES(5,5)"},
		{"key_extra", "after_keyed_block", "INSERT dbo.key19 VALUES(6,6)", "DELETE dbo.key19 WHERE id=6"},
		{"heap_short", "after_heap_block", "DELETE dbo.heap19 WHERE n=3", "INSERT dbo.heap19(n) VALUES(3)"},
		{"heap_extra", "after_heap_block", "INSERT dbo.heap19(n) VALUES(4)", "DELETE dbo.heap19 WHERE n=4"},
		{"heap_value", "after_heap_block", "UPDATE dbo.heap19 SET n=9 WHERE n=3", "UPDATE dbo.heap19 SET n=3 WHERE n=9"},
		{"heap_first_value", "after_heap_block", "UPDATE dbo.heap19 SET fixed=N'abc'", "UPDATE dbo.heap19 SET fixed=NULL"},
		{"spool_first_value", "after_heap_block", "UPDATE dbo.heap19 SET fixed=N'abc'", "UPDATE dbo.heap19 SET fixed=NULL"},
		{"spool_extra", "after_heap_block", "INSERT dbo.heap19(n) VALUES(4)", "DELETE dbo.heap19 WHERE n=4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, dir := m.exportArgs(tc.name), m.file(tc.name)
			if strings.HasPrefix(tc.name, "spool_") {
				args, dir = m.tableSpoolArgs(tc.name + ".json")
			}
			before := m.interruptExport(t, dir, tc.point, args...)
			func() {
				m.db.SQL(t, "USE dbark8\n"+tc.change)
				defer m.db.SQL(t, "USE dbark8\n"+tc.restore)
				m.cli(t, 7, args...)
			}()
			failed := exportFiles(t, dir)
			if failed["source-interrupted"] == "" || failed["manifest.dbk"] != "" || failed["start.dbk"] != before["start.dbk"] {
				t.Fatal("source drift did not permanently invalidate the interrupted export")
			}
			if m.cli(t, 3, args...) != "" || !maps.Equal(failed, exportFiles(t, dir)) {
				t.Fatal("restoring source values allowed the interrupted export to advance")
			}
			if strings.HasSuffix(tc.name, "_first_value") {
				delete(failed, "source-interrupted")
				if !maps.Equal(before, failed) {
					t.Fatal("a block was replaced despite conclusive drift in the first row")
				}
			}
		})
	}
	t.Run("damaged_block", func(t *testing.T) {
		args, dir := m.exportArgs("damaged"), m.file("damaged")
		before := m.interruptExport(t, dir, "after_keyed_block", args...)
		for name := range before {
			id, ok := strings.CutSuffix(name, "-00000000.data")
			if !ok || before[id+".table"] != "" {
				continue
			}
			path := filepath.Join(dir, name)
			data := readFile(t, path)
			writeFile(t, path, []byte("truncated"))
			m.cli(t, 7, args...)
			if exportFiles(t, dir)["source-interrupted"] != "" {
				t.Fatal("local block damage was recorded as a source change")
			}
			writeFile(t, path, []byte(data))
			m.cli(t, 0, args...)
			return
		}
		t.Fatal("missing interrupted keyed block")
	})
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
	m.failAtSourceCheckpoint(t, "wait_after_heap_block", func() {
		writeFile(t, m.file("audit.json"), []byte(strings.Replace(audit, "unchanged", "revoked", 1)))
	}, m.exportArgs("partial")...)
	if _, err := os.Stat(m.file("partial/" + heap + "-00000000.data")); err != nil {
		t.Fatal("missing first durable block")
	}
	writeFile(t, m.file("audit.json"), []byte(audit))
	m.cli(t, 3, m.exportArgs("partial")...)
	for _, name := range []string{heap + "-00000001.data", "manifest.dbk"} {
		if _, err := os.Lstat(m.file("partial/" + name)); !os.IsNotExist(err) {
			t.Fatal("export proceeded after revocation", name)
		}
	}
}

func (m migration) failAtSourceCheckpoint(t *testing.T, point string, trigger func(), args ...string) string {
	t.Helper()
	return m.failAtCheckpoint(t, point, 3, trigger, args...)
}

func (m migration) failAtCheckpoint(t *testing.T, point string, want int, trigger func(), args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, string(m.bin), args...)
	cmd.Dir = m.dir
	cmd.Env = append(append(os.Environ(), m.env...), "DBARK_TEST_POINT="+point)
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
	var messages strings.Builder
	scan := bufio.NewScanner(log)
	for scan.Scan() {
		m.safe(t, scan.Text())
		messages.WriteString(scan.Text() + "\n")
		if scan.Text() == "DBARK_PAUSED "+point && !paused {
			paused = true
			trigger()
			if _, err := in.Write([]byte("g")); err != nil {
				t.Fatal(err)
			}
			in.Close()
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	m.safe(t, out.String())
	if !paused || cmd.ProcessState.ExitCode() != want || want == 3 && out.Len() != 0 {
		t.Fatalf("%s at %s exited %d, paused %t, %s", args[0], point, cmd.ProcessState.ExitCode(), paused, messages.String())
	}
	return messages.String()
}

// The first two responses during DB.Conn are prelogin and TLS. Discovery
// follows the separate source identity check on the established session.
func (m migration) dropStartupResponse(t *testing.T, phase string, audited bool, args ...string) {
	t.Helper()
	start := faultproxy.Start
	if phase == "handshake_reset" {
		start = faultproxy.StartWithReset
	}
	proxy, err := start(t.Context(), m.db.Address)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	m.env = slices.Clone(m.env)
	m.env[0] = strings.Replace(m.env[0], m.db.Address, proxy.Address(), 1)
	arm := func() {
		if err := proxy.Arm(); err != nil {
			t.Fatal(err)
		}
	}
	var log string
	switch phase {
	case "connect", "handshake", "handshake_reset":
		if phase == "connect" {
			arm()
		} else if err := proxy.ArmAfterSetup(); err != nil {
			t.Fatal(err)
		}
		r := m.bin.RunIn(t, m.dir, m.env, args...)
		m.safe(t, r.Stderr+r.Stdout)
		if r.Code != 3 || r.Stdout != "" {
			t.Fatalf("%s during connection acquisition returned %+v", args[0], r)
		}
		log = r.Stderr
	case "discovery":
		log = m.failAtSourceCheckpoint(t, "before_discovery", arm, args...)
	default:
		t.Fatal("unexpected startup phase", phase)
	}
	if !proxy.Dropped() {
		t.Fatal("did not drop a live response during", phase)
	}
	if strings.Contains(log, "source continuity lost") == audited || audited && !strings.Contains(log, "class=connection") {
		t.Error("incorrect startup error classification", log)
	}
}

func TestCaptureSQLServerEvidenceStartupDisconnect(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dbarkfaults"), "", "")
	t.Run("configuration", func(t *testing.T) {
		args, dir := m.exportArgs("config"), m.file("config")
		before := m.interruptExport(t, dir, "after_keyed_block", args...)
		wrongLogin := strings.Replace(m.db.DSN("sa", "NEVER_LOG-invalid"), "database=master", "database=dbark8", 1)
		for _, dsn := range []string{"invalid", wrongLogin} {
			bad := *m
			bad.env = []string{"SRC8=" + dsn, m.env[1]}
			bad.cli(t, 3, args...)
		}
		// The disposable server's private CA is absent from the system roots.
		writeFile(t, m.file("untrusted.yaml"), []byte(strings.Replace(m.yaml, m.db.CAFile, "", 1)))
		m.cli(t, 7, append(args, "--config", "untrusted.yaml")...)
		if !maps.Equal(before, exportFiles(t, dir)) {
			t.Fatal("configuration, authentication or certificate error changed the incomplete export")
		}
		m.cli(t, 0, args...)
	})
	for _, name := range []string{"connect", "handshake", "handshake_reset", "discovery",
		"audited_connect", "audited_handshake", "audited_handshake_reset", "audited_discovery"} {
		t.Run(name, func(t *testing.T) {
			phase, audited := strings.CutPrefix(name, "audited_")
			if audited {
				m.attest(t, "frozen_writes")
			}
			args, dir := m.exportArgs(name), m.file(name)
			before := m.interruptExport(t, dir, "after_keyed_block", args...)
			m.dropStartupResponse(t, phase, audited, args...)
			after := exportFiles(t, dir)
			if audited {
				if !maps.Equal(before, after) {
					t.Fatal("audited disconnect modified the incomplete export")
				}
				m.cli(t, 0, args...)
				return
			}
			if after["source-interrupted"] == "" {
				t.Fatal("unaudited disconnect left a reusable export")
			}
			delete(after, "source-interrupted")
			if !maps.Equal(before, after) || m.cli(t, 3, args...) != "" {
				t.Fatal("startup failure advanced the incomplete export")
			}
		})
	}
}
