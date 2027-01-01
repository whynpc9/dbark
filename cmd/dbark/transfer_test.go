package main_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

type migration struct {
	db      testkit.Database
	bin     testkit.Binary
	dir     string
	env     []string
	yaml    string
	plan    plan.Plan
	proof   string
	hash    string
	private []string // Additional fixture secrets and value markers.
}

func (m migration) file(name string) string { return filepath.Join(m.dir, name) }

func (m migration) safe(t *testing.T, s string) {
	t.Helper()
	for _, marker := range append([]string{"sqlserver://", "dm+tls://", "9223372036854775808", "NEVER_LOG", "NEVER_COPY_DEFAULT", "708824913", "123456789012345678901234567890", m.db.Password}, m.private...) {
		if strings.Contains(s, marker) {
			t.Fatal("sensitive value in output")
		}
	}
}

func (m migration) cli(t *testing.T, code int, args ...string) string {
	t.Helper()
	r := m.bin.RunIn(t, m.dir, m.env, args...)
	m.safe(t, r.Stderr+r.Stdout)
	if r.Code != code {
		t.Fatalf("%s: expected %d, got %+v", args[0], code, r)
	}
	return r.Stdout
}

func prepare(t *testing.T, bin testkit.Binary, dsn, ca string) *migration {
	return prepareWithMapping(t, bin, dsn, ca, true)
}

const dboMapping = "schema_mappings: [{source: dbo}], "

func prepareWithMapping(t *testing.T, bin testkit.Binary, dsn, ca string, explicit bool) *migration {
	t.Helper()
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, `CREATE DATABASE dbark8
GO
USE dbark8
CREATE TABLE dbo.[order"line]]s] (
    [tag] nvarchar(50), [a]]b] bigint NOT NULL PRIMARY KEY, amount decimal(38,8),
    fixed char(4) NOT NULL, nfixed nchar(4), code tinyint, small smallint, n int, note varchar(32))
CREATE TABLE dbo.empty8 (id int NOT NULL PRIMARY KEY)
INSERT INTO dbo.[order"line]]s] VALUES
    (N'中文🧪  ', -9223372036854775808, -123456789012345678901234567890.12345678,'Ab',N'中',255,-32768,-2147483648,'NEVER_LOG'),
    (N'',-3,1.00000001,'','A',NULL,NULL,NULL,''),
    (NULL,0,NULL,'xyz',NULL,0,32767,2147483647,NULL),
    (N'four',9007199254740993,0,'four',N'z',3,0,0,'digits'),
    (N'five',9223372036854775807,19.99,'last',NULL,1,2,3,'end')`)
	m := &migration{db: db, dir: t.TempDir(), bin: bin}
	profile, err := filepath.Abs("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	m.yaml = `format_version: 1
source: {kind: sqlserver, dsn_env: SRC8, schemas: [dbo], ca_file: '` + db.CAFile + `'}
target: {kind: dm8, dsn_env: DST8, namespace: DBARK_PROBE, ca_file: '` + ca + `', profile_file: '` + profile + `'}
limits: {chunk_target_rows: 2, workers: 2, batch_rows: 2}
security: {encryption_key_env: KEY8}
`
	if explicit {
		m.yaml = strings.Replace(m.yaml, "target: {", "target: {"+dboMapping, 1)
	}
	t.Setenv("KEY8", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{17}, 32)))
	m.env = []string{"SRC8=" + strings.Replace(db.DSN("sa", db.Password), "database=master", "database=dbark8", 1), "DST8=" + dsn}
	m.approve(t)
	return m
}

func (m *migration) approve(t *testing.T) {
	t.Helper()
	m.approveMode(t, "frozen_writes")
}

func (m *migration) approveMode(t *testing.T, mode string) {
	t.Helper()
	// Replanning against a different schema or target needs fresh approvals.
	m.yaml, _, _ = strings.Cut(m.yaml, "policy: {type_approvals:")
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	inv, err := catalog.Read(m.file("inv.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.proof = `{"format_version":1,"level":"frozen_writes","epoch":"NEVER_LOG freeze 8",
"database":"dbark8","server_fingerprint":"` + inv.Source.ServerFingerprint + `",
"frozen_at":"2025-01-01T00:00:00Z","writes_stopped":true,"transactions_drained":true,"schema_frozen":true}`
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.cli(t, 3, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "review")
	var review plan.Plan
	if json.Unmarshal([]byte(readFile(t, m.file("review/plan.json"))), &review) != nil {
		t.Fatal("invalid review")
	}
	policy := approveFixtureTypes(t, review)
	if mode != "frozen_writes" {
		policy = strings.Replace(policy, "]}", "], consistency: "+mode+"}", 1)
	}
	m.yaml += policy
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	result := m.cli(t, 0, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "approved")
	var summary struct {
		Hash string `json:"plan_hash"`
	}
	if json.Unmarshal([]byte(result), &summary) != nil {
		t.Fatal("invalid plan summary")
	}
	m.plan, err = plan.Read(m.file("approved/plan.json"), summary.Hash)
	if err != nil {
		t.Fatal(err)
	}
}

// Only the synthetic fixture approves known structural differences.
func approveFixtureTypes(t *testing.T, p plan.Plan) string {
	t.Helper()
	var hashes []string
	for _, o := range p.Objects {
		if o.Decision == plan.Auto {
			continue
		}
		if o.Decision != plan.OverrideRequired || !o.BehaviorChanged || len(o.TypeApprovalHash) != 64 || len(o.Reasons) != 1 || o.Reasons[0] != "type_behavior_approval_required" {
			t.Fatalf("unexpected planning refusal for %s: %v", o.Name, o.Reasons)
		}
		hashes = append(hashes, o.TypeApprovalHash)
	}
	if len(hashes) == 0 {
		t.Fatal("fixture semantics were not disclosed")
	}
	return "policy: {type_approvals: [" + strings.Join(hashes, ", ") + "]}\n"
}

func (m *migration) capture(t *testing.T, name string, code int) capture.Manifest {
	t.Helper()
	out := m.cli(t, code, "capture", "--plan", "approved/plan.json", "--expected-plan-hash", m.plan.PlanHash,
		"--freeze-evidence", "freeze.json", "--out", name)
	if code != 0 {
		return capture.Manifest{}
	}
	m.safe(t, readFile(t, m.file(name)))
	var h capture.Header
	if json.Unmarshal([]byte(out), &h) != nil || h.Status != "captured" || h.ReadyForCutover || h.PlanHash != m.plan.PlanHash ||
		h.Level != m.plan.Policy.Consistency || len(h.SourceIdentity) != 64 || len(h.EvidenceHash) != 64 || len(h.CaptureHash) != 64 {
		t.Fatal("invalid capture summary")
	}
	m.hash = h.CaptureHash
	key, err := capture.Key("KEY8")
	if err != nil {
		t.Fatal(err)
	}
	data, err := capture.Read(m.file(name), m.plan, h.CaptureHash, key)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCaptureSQLServer(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.Build(t, "dbark"), "", "")
	m.cli(t, 7, "capture", "--plan", "approved/plan.json", "--expected-plan-hash", "wrong", "--freeze-evidence", "freeze.json", "--out", "bad")
	m.cli(t, 2, "capture", "--plan", "approved/plan.json", "--freeze-evidence", "freeze.json", "--out", "bad")
	data := m.capture(t, "capture.json", 0)
	if len(data.Tables) != 2 || data.Epoch.Evidence.Description != "NEVER_LOG freeze 8" {
		t.Fatal("missing table or epoch")
	}
	for i, table := range data.Tables {
		c := table.Chunks
		if m.plan.Objects[i].Name == "empty8" {
			if len(c) != 1 || table.Rows != 0 || c[0].After != nil || c[0].Through != nil {
				t.Fatal("missing empty range")
			}
		} else if table.Rows != 5 || len(c) != 3 || c[0].After != nil || *c[0].Through != -3 || *c[1].After != -3 ||
			*c[1].Through != 9007199254740993 || *c[2].After != 9007199254740993 || c[2].Through != nil ||
			c[0].Rows != 2 || c[1].Rows != 2 || c[2].Rows != 1 {
			t.Fatal("wrong sealed integer ranges")
		}
	}
	m.capture(t, "capture.json", 7)
	before := m.hash
	tuned := strings.Replace(m.yaml, "workers: 2, batch_rows: 2", "workers: 1, batch_rows: 1", 1)
	writeFile(t, m.file("migration.yaml"), []byte(tuned))
	m.capture(t, "again", 0)
	if before != m.hash {
		t.Fatal("tuning changed sealed chunks")
	}
	for _, change := range []struct {
		from, to string
		code     int
	}{
		{"dbark8", "another", 7}, {"true", "false", 3}, {"frozen_writes", "live_snapshot", 3},
		{`"schema_frozen":true`, `"schema_frozen":true,"valid_until":"2025-01-02T00:00:00Z"`, 3},
	} {
		writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, change.from, change.to, 1)))
		m.capture(t, "bad", change.code)
	}
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	m.db.SQL(t, `USE dbark8
UPDATE dbo.[order"line]]s] SET nfixed=N'🧪' WHERE [a]]b]=0`)
	m.capture(t, "bad", 3)
	m.db.SQL(t, "USE dbark8\nALTER TABLE dbo.empty8 ADD extra int")
	m.capture(t, "bad", 7)
	if _, err := os.Stat(m.file("bad")); !os.IsNotExist(err) {
		t.Fatal("published unapproved capture")
	}
	if got := m.db.SQL(t, `SELECT COUNT_BIG(*) FROM dbark8.dbo.[order"line]]s] WHERE [a]]b] IN (-9223372036854775808,9223372036854775807)`); got != "2" {
		t.Fatal("source extremes changed")
	}
}

func (m migration) exportArgs(name string) []string {
	return []string{"capture", "--plan", "approved/plan.json", "--expected-plan-hash", m.plan.PlanHash, "--freeze-evidence", "freeze.json", "--package-out", name}
}

// A fixture table fits on one encrypted sort page. Reserve its row hashes
// and the GCM nonce and tag in addition to the actual sealed file sizes.
func (m migration) limitPackageScratch(t *testing.T, dir string, scratch int64) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	budget := scratch
	for _, f := range files {
		info, err := f.Info()
		if err != nil {
			t.Fatal(err)
		}
		budget += info.Size()
	}
	limits := fmt.Sprintf("limits: {temp_disk_budget_bytes: %d, ", budget)
	writeFile(t, m.file("migration.yaml"), []byte(strings.Replace(m.yaml, "limits: {", limits, 1)))
}

func exportFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	sums := make(map[string]string)
	for _, file := range files {
		sums[file.Name()] = artifact.SHA256([]byte(readFile(t, filepath.Join(dir, file.Name()))))
	}
	return sums
}

func TestCaptureSQLServerRecoverApproval(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.Build(t, "dbark"), "", "")
	other := append(m.exportArgs("other"), "--out", "other.json")
	first := m.cli(t, 0, other...)
	retry := m.bin.RunIn(t, m.dir, m.env, other...)
	m.safe(t, retry.Stdout+retry.Stderr)
	if first == "" || retry.Code != 0 || retry.Stdout != first {
		t.Fatal("retry did not reproduce the original header")
	}
	if strings.Count(retry.Stderr, "resources sampled_heap_peak_bytes=") != 1 {
		t.Fatal("expected exactly one resource report during approval recovery")
	}
	args := m.exportArgs("package")
	withOutput := append(m.exportArgs("package"), "--out", "missing/approval.json")
	if out := m.cli(t, 7, withOutput...); out != "" {
		t.Fatal("premature approval")
	}
	before := exportFiles(t, m.file("package"))
	if before["manifest.dbk"] == "" {
		t.Fatal("failure did not occur after sealing")
	}
	writeFile(t, m.file("freeze.json"), []byte(strings.Replace(m.proof, "freeze 8", "freeze 18", 1)))
	if m.cli(t, 7, args...) != "" {
		t.Fatal("recovered an unrelated freeze epoch")
	}
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	if err := os.Symlink(m.file("package"), m.file("alias")); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{"package/extra", "alias/extra", "other.json"} {
		m.cli(t, 7, append(args, "--out", dest)...)
	}
	if !maps.Equal(before, exportFiles(t, m.file("package"))) {
		t.Fatal("wrote inside the sealed package")
	}
	if err := os.Mkdir(m.file("missing"), 0700); err != nil {
		t.Fatal(err)
	}
	m.env = []string{"SRC8=", m.env[1]}
	m.yaml = strings.Replace(m.yaml, "dsn_env: SRC8, ", "", 1)
	const page = 5*32 + 28
	m.limitPackageScratch(t, m.file("package"), page-1)
	if m.cli(t, 3, withOutput...) != "" {
		t.Fatal("approved an over-budget package")
	}
	if _, err := os.Lstat(m.file("missing/approval.json")); !os.IsNotExist(err) {
		t.Fatal("published before the bounded sort completed")
	}
	m.limitPackageScratch(t, m.file("package"), page)
	result := m.cli(t, 0, withOutput...)
	var h capture.Header
	if json.Unmarshal([]byte(result), &h) != nil || h.PlanHash != m.plan.PlanHash || len(h.CaptureHash) != 64 || h.PackageHash == "" {
		t.Fatal("missing recovered approval")
	}
	key, err := capture.Key("KEY8")
	if err != nil {
		t.Fatal(err)
	}
	path := m.file("missing/approval.json")
	if _, err := capture.Read(path, m.plan, h.CaptureHash, key); err != nil {
		t.Fatal(err)
	}
	external := readFile(t, path)
	// Retrying after --out succeeded but stdout was lost must not
	// regenerate a nonce, a timestamp or any of the package files.
	if m.cli(t, 0, withOutput...) != result || m.cli(t, 0, args...) != result || readFile(t, path) != external || !maps.Equal(before, exportFiles(t, m.file("package"))) {
		t.Fatal("recovery modified a sealed approval")
	}
	writeFile(t, path, []byte("unrelated"))
	m.cli(t, 7, withOutput...)
	if readFile(t, path) != "unrelated" {
		t.Fatal("overwrote an unrelated file")
	}
	wrong := *m
	wrong.env = append(wrong.env, "KEY8="+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{88}, 32)))
	if wrong.cli(t, 7, args...) != "" {
		t.Fatal("published approval with bad key")
	}
	for file := range before {
		if strings.HasSuffix(file, ".data") {
			writeFile(t, m.file("package/"+file), []byte("truncated"))
			if m.cli(t, 7, args...) != "" {
				t.Fatal("published approval for broken data")
			}
			return
		}
	}
	t.Fatal("missing data file")
}
