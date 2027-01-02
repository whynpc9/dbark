package main_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/testkit"
)

const (
	privacySourceLit = "SRC_LIT_41_NO_LEAK"
	privacyBizVal1   = "BIZ_ROW_VAL_41_NO_LEAK"
	privacyBizVal2   = "SECOND_ROW_41_NO_LEAK"
	privacyTimeEast  = "2024-03-01T00:15:57.1234567+08:00"
	privacyTimeWest  = "2024-02-29T12:45:57.1234567-03:30"
	privacyFakeDSN   = "FakeDsn41!"
	privacyFakePwd   = "FakePwd41!"
	privacyFakeTok   = "FakeBearer41_0123456789abcdef"
)

const progPrivacySource = `SET QUOTED_IDENTIFIER ON
GO
CREATE TABLE dbo.Orders (id int NOT NULL PRIMARY KEY, amount decimal(19,4) NOT NULL, rate decimal(5,4) NOT NULL, note nvarchar(64) NULL, placed_at datetimeoffset(7) NOT NULL)
GO
INSERT INTO dbo.Orders (id, amount, rate, note, placed_at) VALUES
  (1, 125.5000, 0.1000, 'BIZ_ROW_VAL_41_NO_LEAK', '` + privacyTimeEast + `'),
  (2, 50.0000, 0.0000, 'SECOND_ROW_41_NO_LEAK', '` + privacyTimeWest + `')
GO
CREATE FUNCTION dbo.fn_net(@amount decimal(19,4), @rate decimal(5,4)) RETURNS decimal(19,4) AS
BEGIN
  IF @rate IS NULL OR @rate = 0 /* SRC_LIT_41_NO_LEAK */ RETURN @amount
  RETURN @amount * (1 - @rate)
END
GO
CREATE FUNCTION dbo.fn_total(@id int) RETURNS decimal(19,4) AS
BEGIN
  DECLARE @v decimal(19,4) = 0
  SELECT @v = COALESCE(SUM(amount), 0) FROM dbo.Orders WHERE id = @id AND 'SRC_LIT_41_NO_LEAK' <> ''
  RETURN @v
END
GO
CREATE FUNCTION dbo.fn_secret(@x int) RETURNS int AS
BEGIN
  DECLARE @dsn varchar(200) = 'sqlserver://u:FakeDsn41!@127.0.0.1:1433?database=prog41'
  DECLARE @db_password varchar(64) = 'FakePwd41!'
  DECLARE @hdr varchar(200) = 'Authorization: Bearer FakeBearer41_0123456789abcdef'
  DECLARE @pem varchar(200) = '-----BEGIN PRIVATE KEY-----'
  RETURN @x
END
GO
`

const privacyGoodTotal = `CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AS
  V DECIMAL(19,4) := 0;
BEGIN
  SELECT COALESCE(SUM("amount"), 0) INTO V FROM "Orders" WHERE "id" = ID;
  RETURN V;
END;
`

func TestProgPrivacySQLServer(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, "CREATE DATABASE prog41\nGO\nUSE prog41\nGO\n"+progPrivacySource)
	profilePath, err := filepath.Abs("../../evidence/programmability/dm8/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	bin := testkit.Build(t, "dbark")
	dir := t.TempDir()
	keyVal := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x41}, 32))
	srcDSN := strings.Replace(db.DSN("sa", db.Password), "database=master", "database=prog41", 1)
	yaml := `format_version: 1
source: {kind: sqlserver, dsn_env: SRC41, schemas: [dbo], ca_file: '` + db.CAFile + `'}
target: {` + dboMapping + `kind: dm8, dsn_env: DST41, namespace: DBARK_PROBE, ca_file: '', profile_file: '` + profilePath + `'}
security: {encryption_key_env: KEY41}
`
	writeFile(t, filepath.Join(dir, "migration.yaml"), []byte(yaml))

	forbidden := []string{
		privacySourceLit, privacyBizVal1, privacyBizVal2, privacyTimeEast, privacyTimeWest,
		privacyFakeDSN, privacyFakePwd, privacyFakeTok,
		"-----BEGIN PRIVATE KEY-----", "sqlserver://", db.Password, keyVal,
	}
	checkClean := func(t testing.TB, label, text string) {
		t.Helper()
		for i, s := range forbidden {
			if strings.Contains(text, s) {
				t.Fatalf("%s leaked sensitive marker %d", label, i)
			}
		}
	}
	opEnv := []string{"SRC41=" + srcDSN, "DST41=", "KEY41=" + keyVal}
	runCLI := func(code int, env []string, args ...string) testkit.Output {
		t.Helper()
		out := bin.RunIn(t, dir, env, args...)
		checkClean(t, strings.Join(args, " "), out.Stdout+"\n"+out.Stderr)
		if out.Code != code {
			t.Fatalf("%v: want exit %d, got %+v", args, code, out)
		}
		return out
	}

	runCLI(0, opEnv, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	runCLI(3, opEnv, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "approved")
	var p plan.Plan
	if json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "approved/plan.json"))), &p) != nil {
		t.Fatal("invalid plan")
	}
	var approvals []string
	for _, o := range p.Objects {
		if o.Kind == "table" && o.TypeApprovalHash != "" {
			approvals = append(approvals, o.TypeApprovalHash)
		}
	}
	if len(approvals) > 0 {
		writeFile(t, filepath.Join(dir, "migration.yaml"), []byte(yaml+"policy: {type_approvals: ["+strings.Join(approvals, ", ")+"]}\n"))
		runCLI(3, opEnv, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "approved2")
		if json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "approved2/plan.json"))), &p) != nil {
			t.Fatal("invalid approved plan")
		}
		if err := os.RemoveAll(filepath.Join(dir, "approved")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, "approved2"), filepath.Join(dir, "approved")); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range p.Objects {
		if o.Kind == "table" && o.Decision != plan.Auto {
			t.Fatalf("fixture table is %s: %v", o.Decision, o.Reasons)
		}
	}

	runCLI(0, opEnv, "prog", "inspect", "--config", "migration.yaml", "--json")
	runCLI(0, opEnv, "prog", "triage", "--json")
	initOut := runCLI(0, opEnv, "prog", "workspace", "init", "--config", "migration.yaml",
		"--plan", "approved/plan.json", "--expected-plan-hash", p.PlanHash, "--json")

	// Stderr must warn about suspected secrets without printing any secret.
	if !strings.Contains(initOut.Stderr, "suspected secrets flagged") || !strings.Contains(initOut.Stderr, "[dbo].[fn_secret]") {
		t.Fatalf("expected secret-scan warning on stderr, got: %q", initOut.Stderr)
	}

	// Agent has zero credentials.
	agent := testkit.Agent{
		Binary: bin, Dir: dir, Prog: "prog", Config: "migration.yaml",
		Check: func(tb testing.TB, out testkit.Output) { checkClean(tb, "agent", out.Stdout+"\n"+out.Stderr) },
	}

	// Check fn_secret context and meta: flagged, non-leaking, heuristic limitation stated.
	secOut := agent.CLI(t, "context", "dbo.fn_secret")
	if secOut.Code != 0 {
		t.Fatalf("context fn_secret: %+v", secOut)
	}
	var secCtx struct {
		StableID   string `json:"stable_id"`
		SecretScan struct {
			Rules          string `json:"rules"`
			Status         string `json:"status"`
			ReviewRequired bool   `json:"review_required"`
			Limitation     string `json:"limitation"`
			Findings       []struct {
				Category string `json:"category"`
				Rule     string `json:"rule"`
				Region   string `json:"region"`
				File     string `json:"file"`
				Line     int    `json:"line"`
				Column   int    `json:"column"`
			} `json:"findings"`
		} `json:"secret_scan"`
		Fixtures struct {
			Mode                string `json:"mode"`
			Sensitive           bool   `json:"sensitive"`
			RealSamplesApproved bool   `json:"real_samples_approved"`
		} `json:"fixtures"`
	}
	if json.Unmarshal([]byte(secOut.Stdout), &secCtx) != nil {
		t.Fatalf("invalid context JSON: %s", secOut.Stdout)
	}
	if secCtx.SecretScan.Status != "suspected_secrets" || !secCtx.SecretScan.ReviewRequired ||
		len(secCtx.SecretScan.Findings) < 4 || !strings.Contains(secCtx.SecretScan.Limitation, "heuristic") {
		t.Fatalf("unexpected secret_scan: %+v", secCtx.SecretScan)
	}
	if secCtx.Fixtures.Mode != samples.ModeSynthetic || secCtx.Fixtures.Sensitive || secCtx.Fixtures.RealSamplesApproved {
		t.Fatalf("unexpected default fixture policy: %+v", secCtx.Fixtures)
	}

	// Owned non-source metadata files must never contain secrets or business values.
	secDir := filepath.Join(dir, "prog", secCtx.StableID)
	for _, rel := range []string{"meta.json", "context.json", "outline.json", "../prog-inventory.json", "../prog-triage.json"} {
		checkClean(t, rel, readFile(t, filepath.Join(secDir, rel)))
	}

	// Check fn_total default: clean scan, synthetic_only, non-sensitive.
	totOut := agent.CLI(t, "context", "dbo.fn_total")
	if totOut.Code != 0 || !strings.Contains(totOut.Stdout, `"status": "clean"`) && !strings.Contains(totOut.Stdout, `"status":"clean"`) ||
		!strings.Contains(totOut.Stdout, `"mode":"synthetic_only"`) {
		t.Fatalf("unexpected fn_total context: %+v", totOut)
	}
	totDir := agent.Workspace(t, "dbo.fn_total")

	// Non-interactive real sample approval and --yes must be refused.
	runCLI(2, opEnv, "prog", "workspace", "sample", "dbo.fn_total", "--config", "migration.yaml", "--reason", "edge case", "--json")
	runCLI(2, opEnv, "prog", "workspace", "sample", "dbo.fn_total", "--config", "migration.yaml", "--reason", "edge case", "--yes", "--json")

	if runtime.GOOS != "linux" {
		return
	}

	sampleArgs := []string{"prog", "workspace", "sample", "dbo.fn_total", "--config", "migration.yaml", "--reason", "verify rounding", "--limit", "5", "--json"}
	// Missing encryption key fails closed before prompting.
	noKeyOut := bin.RunTTY(t, dir, []string{"SRC41=" + srcDSN, "DST41="}, "confirm", "", sampleArgs...)
	checkClean(t, "no-key", noKeyOut.Stdout+"\n"+noKeyOut.Stderr)
	if noKeyOut.Code != 7 {
		t.Fatalf("expected exit 7 without artifact key, got %+v", noKeyOut)
	}
	// Wrong confirmation changes nothing.
	for _, bad := range []string{"y", "[dbo].[fn_total] "} {
		out := bin.RunTTY(t, dir, opEnv, "confirm real sample rows: ", bad, sampleArgs...)
		checkClean(t, "wrong-confirm", out.Stdout+"\n"+out.Stderr)
		if out.Code != 2 {
			t.Fatalf("wrong confirm %q: want 2, got %+v", bad, out)
		}
	}
	if _, err := os.Lstat(filepath.Join(totDir, samples.File)); !os.IsNotExist(err) {
		t.Fatal("samples/rows.enc created without confirmation")
	}

	// Valid interactive approval marks workspace sensitive and encrypts rows.
	// First verify --claim enforcement: claiming dbo.fn_total blocks sample
	// without the matching token, and a loose 0644 target.sql is refused
	// without being chmodded.
	nextOut := agent.CLI(t, "next", "dbo.fn_total", "--as", "a1")
	var claimed struct {
		Claim   string `json:"claim"`
		ClaimID string `json:"claim_id"`
	}
	if nextOut.Code != 0 || json.Unmarshal([]byte(nextOut.Stdout), &claimed) != nil || claimed.Claim == "" {
		t.Fatalf("next dbo.fn_total: %+v", nextOut)
	}
	unclaimedOut := bin.RunTTY(t, dir, opEnv, "confirm", "", sampleArgs...)
	checkClean(t, "sample-without-claim", unclaimedOut.Stdout+"\n"+unclaimedOut.Stderr)
	if unclaimedOut.Code != 3 {
		t.Fatalf("sample without --claim on claimed object should exit 3, got %+v", unclaimedOut)
	}
	sampleWithClaim := append(append([]string{}, sampleArgs...), "--claim", claimed.Claim)

	// Loose 0644 target.sql is refused cleanly without mutating permissions.
	targetPath := filepath.Join(totDir, "target.sql")
	if err := os.WriteFile(targetPath, []byte(privacyGoodTotal), 0644); err != nil {
		t.Fatal(err)
	}
	loosePreOut := bin.RunTTY(t, dir, opEnv, "confirm", "", sampleWithClaim...)
	checkClean(t, "sample-loose-target", loosePreOut.Stdout+"\n"+loosePreOut.Stderr)
	if loosePreOut.Code != 7 || !strings.Contains(loosePreOut.Stderr, "0600") {
		t.Fatalf("sample with 0644 target.sql should exit 7 with clear message, got %+v", loosePreOut)
	}
	if st, err := os.Lstat(targetPath); err != nil || st.Mode().Perm() != 0644 {
		t.Fatalf("sample mutated target.sql mode: %v %v", st, err)
	}
	if err := os.Remove(targetPath); err != nil {
		t.Fatal(err)
	}

	okOut := bin.RunTTY(t, dir, opEnv, "confirm real sample rows: ", "[dbo].[fn_total]", sampleWithClaim...)
	checkClean(t, "sample-approve", okOut.Stdout+"\n"+okOut.Stderr)
	if okOut.Code != 0 || !strings.Contains(okOut.Stdout, `"real_samples_approved"`) || !strings.Contains(okOut.Stdout, `"sensitive":true`) {
		t.Fatalf("sample approval failed: %+v", okOut)
	}
	if relOut := agent.CLI(t, "release", "dbo.fn_total", "--claim", claimed.Claim); relOut.Code != 0 {
		t.Fatalf("release: %+v", relOut)
	}

	// Ciphertext on disk must be 0600 inside 0700 samples/ and contain no plaintext values.
	encPath := filepath.Join(totDir, samples.File)
	encInfo, err := os.Lstat(encPath)
	if err != nil || encInfo.Mode().Perm() != 0600 {
		t.Fatalf("samples/rows.enc mode: %v %v", encInfo, err)
	}
	dirInfo, err := os.Lstat(filepath.Join(totDir, "samples"))
	if err != nil || dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("samples/ dir mode: %v %v", dirInfo, err)
	}
	rawEnc, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawEnc, []byte(privacyBizVal1)) || bytes.Contains(rawEnc, []byte(privacyBizVal2)) {
		t.Fatal("samples/rows.enc contains plaintext business values")
	}
	checkClean(t, "sensitive meta.json", readFile(t, filepath.Join(totDir, "meta.json")))
	checkClean(t, "sensitive context.json", readFile(t, filepath.Join(totDir, "context.json")))

	// Context reflects sensitivity and approval without leaking values.
	ctxAfter := agent.CLI(t, "context", "dbo.fn_total")
	if ctxAfter.Code != 0 || !strings.Contains(ctxAfter.Stdout, `"sensitive":true`) || !strings.Contains(ctxAfter.Stdout, `"encrypted_file":"samples/rows.enc"`) {
		t.Fatalf("context after approval: %+v", ctxAfter)
	}

	// Authorized decryption recovers exact rows; wrong key fails.
	t.Setenv("KEY41", keyVal)
	root, err := workspace.Open(filepath.Join(dir, "prog"))
	if err != nil {
		t.Fatal(err)
	}
	obj, err := root.Find("dbo.fn_total")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := root.Workspace(obj)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := ws.ReadSamples("KEY41")
	if err != nil || len(bundle.Tables) != 1 || len(bundle.Tables[0].Rows) != 2 {
		t.Fatalf("ReadSamples: expected two rows from one table, err %v", err)
	}
	for i, want := range []struct{ note, placedAt string }{
		{privacyBizVal1, privacyTimeEast},
		{privacyBizVal2, privacyTimeWest},
	} {
		row := bundle.Tables[0].Rows[i]
		if len(row) != 5 || row[3].Value != want.note || row[4].Kind != "time" || row[4].Value != want.placedAt {
			t.Fatalf("sample row %d lost its note, local clock or datetimeoffset", i)
		}
	}
	t.Setenv("WRONG41", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x99}, 32)))
	if _, err := ws.ReadSamples("WRONG41"); err == nil {
		t.Fatal("ReadSamples succeeded with wrong key")
	}
	ws.Close()
	root.Close()

	// Sensitive workspace enforces 0600 on agent files and rejects strangers in samples/.
	if err := os.WriteFile(filepath.Join(totDir, "target.sql"), []byte(privacyGoodTotal), 0644); err != nil {
		t.Fatal(err)
	}
	if out := agent.CLI(t, "lint", "dbo.fn_total"); out.Code != 7 {
		t.Fatalf("loose target.sql in sensitive workspace should exit 7, got %+v", out)
	}
	if err := os.Chmod(filepath.Join(totDir, "target.sql"), 0600); err != nil {
		t.Fatal(err)
	}
	if out := agent.CLI(t, "lint", "dbo.fn_total"); out.Code != 0 {
		t.Fatalf("0600 target.sql in sensitive workspace should lint ok, got %+v", out)
	}
	if err := os.Chmod(encPath, 0644); err != nil {
		t.Fatal(err)
	}
	if out := agent.CLI(t, "lint", "dbo.fn_total"); out.Code != 7 {
		t.Fatalf("loose samples/rows.enc should exit 7, got %+v", out)
	}
	if err := os.Chmod(encPath, 0600); err != nil {
		t.Fatal(err)
	}
	stranger := filepath.Join(totDir, "samples", "plain.json")
	if err := os.WriteFile(stranger, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if out := agent.CLI(t, "lint", "dbo.fn_total"); out.Code != 7 {
		t.Fatalf("stranger file in samples/ should exit 7, got %+v", out)
	}
	_ = os.Remove(stranger)

	// Repeat workspace init with the SAME plan preserves approved samples.
	runCLI(0, opEnv, "prog", "workspace", "init", "dbo.fn_total", "--config", "migration.yaml",
		"--plan", "approved/plan.json", "--expected-plan-hash", p.PlanHash, "--json")
	if _, err := os.Lstat(encPath); err != nil {
		t.Fatalf("same-plan workspace init dropped samples/rows.enc: %v", err)
	}

	// Re-binding a different plan (same source object) invalidates approved
	// samples, forbids reading them, marks dbo.fn_total needs_init/plan_changed,
	// and workspace init clears the stale ciphertext cleanly.
	yaml2 := readFile(t, filepath.Join(dir, "migration.yaml"))
	if strings.Contains(yaml2, "policy: {") {
		yaml2 = strings.Replace(yaml2, "policy: {", "policy: {consistency: immutable_source, ", 1)
	} else {
		yaml2 += "policy: {consistency: immutable_source}\n"
	}
	writeFile(t, filepath.Join(dir, "migration.yaml"), []byte(yaml2))
	runCLI(3, opEnv, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "approved_p2")
	var p2 plan.Plan
	if json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "approved_p2/plan.json"))), &p2) != nil || p2.PlanHash == p.PlanHash {
		t.Fatalf("expected a distinct plan hash, got %s vs %s", p2.PlanHash, p.PlanHash)
	}
	// Re-bind via fn_net only, leaving fn_total un-refreshed under the new plan.
	runCLI(0, opEnv, "prog", "workspace", "init", "dbo.fn_net", "--config", "migration.yaml",
		"--plan", "approved_p2/plan.json", "--expected-plan-hash", p2.PlanHash, "--json")
	if out := agent.CLI(t, "lint", "dbo.fn_total"); out.Code != 3 {
		t.Fatalf("lint after plan rebind should exit 3 (stale), got %+v", out)
	}
	if statusOut := agent.CLI(t, "status", "dbo.fn_total"); statusOut.Code != 0 || !strings.Contains(statusOut.Stdout, `"reason":"plan_changed"`) || !strings.Contains(statusOut.Stdout, `"queue":"needs_init"`) {
		t.Fatalf("status after plan rebind should show needs_init/plan_changed, got %+v", statusOut)
	}
	root2, err := workspace.Open(filepath.Join(dir, "prog"))
	if err != nil {
		t.Fatal(err)
	}
	obj2, _ := root2.Find("dbo.fn_total")
	ws2, err := root2.Workspace(obj2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws2.ReadSamples("KEY41"); err == nil {
		t.Fatal("ReadSamples succeeded across plan rebind")
	}
	ws2.Close()
	root2.Close()

	// Refreshing dbo.fn_total under the new plan deletes stale samples and resets to synthetic_only.
	runCLI(0, opEnv, "prog", "workspace", "init", "dbo.fn_total", "--config", "migration.yaml", "--json")
	if _, err := os.Lstat(encPath); !os.IsNotExist(err) {
		t.Fatal("stale samples/rows.enc survived plan rebind init")
	}
	if ctxPlanReset := agent.CLI(t, "context", "dbo.fn_total"); ctxPlanReset.Code != 0 || !strings.Contains(ctxPlanReset.Stdout, `"mode":"synthetic_only"`) || !strings.Contains(ctxPlanReset.Stdout, `"sensitive":false`) {
		t.Fatalf("workspace did not reset to synthetic_only after plan rebind: %+v", ctxPlanReset)
	}

	// Re-approve real samples under p2, then verify source change clears them too.
	okOut2 := bin.RunTTY(t, dir, opEnv, "confirm real sample rows: ", "[dbo].[fn_total]", sampleArgs...)
	checkClean(t, "sample-reapprove-p2", okOut2.Stdout+"\n"+okOut2.Stderr)
	if okOut2.Code != 0 {
		t.Fatalf("re-approval under plan 2 failed: %+v", okOut2)
	}

	// Source definition change drops stale real sample approval on re-init.
	db.SQL(t, "USE prog41\nGO\nALTER FUNCTION dbo.fn_total(@id int) RETURNS decimal(19,4) AS BEGIN RETURN 0 END")
	runCLI(0, opEnv, "prog", "inspect", "--config", "migration.yaml", "--json")
	runCLI(0, opEnv, "prog", "triage", "--json")
	runCLI(0, opEnv, "prog", "workspace", "init", "dbo.fn_total", "--config", "migration.yaml",
		"--plan", "approved_p2/plan.json", "--expected-plan-hash", p2.PlanHash, "--json")
	if _, err := os.Lstat(encPath); !os.IsNotExist(err) {
		t.Fatal("stale samples/rows.enc survived source change")
	}
	if ctxReset := agent.CLI(t, "context", "dbo.fn_total"); ctxReset.Code != 0 || !strings.Contains(ctxReset.Stdout, `"mode":"synthetic_only"`) || !strings.Contains(ctxReset.Stdout, `"sensitive":false`) {
		t.Fatalf("workspace did not reset to synthetic_only: %+v", ctxReset)
	}
}
