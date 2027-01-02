//go:build dm8

package main_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Only the fixture operator receives the data endpoints, the artifact key
// and the signing file. The scripted agent receives the two test accounts.
type programFixture struct {
	proxy *faultproxy.Proxy
	route func()
	*diffRun
	data        *migration
	fault       testkit.Binary
	signer, key string
	plan        deploy.Plan
	offline     bool
}

func programSetup(t *testing.T) *programFixture {
	t.Helper()
	return programSetupSource(t, progSource)
}

func programSetupSource(t *testing.T, definitions string) *programFixture {
	t.Helper()
	source, _, _ := strings.Cut(definitions, "CREATE PROCEDURE dbo.p_remote")
	return programSetupObjects(t, programSetupSpec{source: source, tables: 1, exclusions: 5, twin: true, objects: []string{netName, totalName}})
}

type programSetupSpec struct {
	source             string
	tables, exclusions int
	twin, prereq       bool
	objects            []string
}

func programSetupObjects(t *testing.T, spec programSetupSpec) *programFixture {
	t.Helper()
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-prog-deploy")
	}
	dm := testkit.StartDM8(t)
	dm.PreparePrograms(t)
	proxy, err := faultproxy.Start(t.Context(), dm.Address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proxy.Close)
	dsn, ca, route := dm.GatewayWithProxy(t, proxy)
	box, witness := dm.ProgramURLs(dsn)
	source := spec.source + `CREATE PROCEDURE dbo.p_move AS SELECT id FROM dbo.Orders
GO
CREATE PROCEDURE dbo.p_unused AS SELECT id FROM dbo.Orders
GO
INSERT dbo.Orders (id,amount,rate) VALUES(7,80.0,0.25),(9,14,0)
GO
`
	var accounts, twin string
	if spec.twin {
		accounts = twinAccount
	}
	p := startProgData(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca, source, accounts, spec.prereq)
	d := &diffRun{dm: dm, progRun: p}
	if spec.twin {
		d.restore(t, "twin35")
		twin = strings.Replace(strings.TrimPrefix(p.env[0], "SRC35="), "database=prog35", "database=twin35", 1)
	}
	secret := make([]byte, 32)
	rand.Read(secret)
	p.env = append(p.env, "BOX35="+box, "WIT35="+witness, "TWIN35="+twin, "KEY35="+base64.StdEncoding.EncodeToString(secret))
	clear(secret)
	p.private = []string{"NEVER_LOG", "10.0005", "中文", "database=", "fixture-secret", "self-reported-marker"}
	d.a = p.agent
	d.a.Env = []string{"BOX35=" + box, "TWIN35=" + twin, "SRC35=", "DST35=", "WIT35=", "KEY35="}
	m := &migration{db: p.db, bin: p.bin, dir: p.dir, env: p.env, private: p.private}
	f := &programFixture{proxy: proxy, route: route, diffRun: d, data: m, fault: testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("cannot generate the fixture signing key")
	}
	defer clear(key)
	credentials := t.TempDir()
	if os.Chmod(credentials, 0700) != nil {
		t.Fatal("cannot restrict credential directory")
	}
	f.key = filepath.Join(credentials, "test.seed")
	f.signer = artifact.SHA256(pub)
	writeFile(t, f.key, []byte(base64.StdEncoding.EncodeToString(key.Seed())+"\n"))
	f.approveDataPlan(t, spec.tables, spec.exclusions, spec.prereq)
	f.run(t, 0, "inspect", "--config", "migration.yaml")
	f.run(t, 0, "triage")
	f.terminal(t, 0, "to confirm: ", "[dbo].[p_move]", "exclude", "dbo.p_move", "--reason", "external logic", "--move-to-app", "billing")
	f.terminal(t, 0, "to confirm: ", "[dbo].[p_unused]", "exclude", "dbo.p_unused", "--reason", "unused in fixture")
	f.run(t, 0, f.initArgs(spec.objects...)...)
	f.run(t, 0, f.config("sandbox", "init")...)
	if spec.twin {
		f.run(t, 0, f.config("twin", "init")...)
	}
	return f
}

// Approve data exclusions. For a prerequisite fixture, the affected table
// must still be blocked until a signed package is bound. Each program stays in the
// discovery set, with its own reviewed exclusion from the table transfer.
func (f *programFixture) approveDataPlan(t *testing.T, tables, exclusions int, prereq bool) {
	t.Helper()
	m := f.data
	var old plan.Plan
	if json.Unmarshal([]byte(readFile(t, m.file("approved/plan.json"))), &old) != nil || old.Executable {
		t.Fatal("missing blocked draft")
	}
	if err := os.Rename(m.file("approved"), m.file("data-review")); err != nil {
		t.Fatal(err)
	}
	base, _, _ := strings.Cut(readFile(t, m.file("migration.yaml")), "policy:")
	base = strings.Replace(base, "security: {", "security: {spool_dir: scratch, ", 1)
	var excluded []config.Exclusion
	for _, o := range old.Objects {
		if o.Kind == "table" || o.Rule != nil || triggerHost(o, old.Objects) || prereq && o.Kind == "view" {
			continue
		}
		excluded = append(excluded, config.Exclusion{ObjectID: o.StableID, Reason: "review independently", Approval: config.Approval{Ref: "DB-37"}})
	}
	if len(excluded) != exclusions {
		t.Fatalf("unexpected number of program exclusions %d", len(excluded))
	}
	write := func() {
		policy, err := json.Marshal(map[string]any{"type_approvals": append([]string{}, old.Policy.TypeApprovals...), "structure_approvals": append([]config.StructureApproval{}, old.Policy.StructureApprovals...), "exclusions": excluded})
		if err != nil {
			t.Fatal(err)
		}
		m.yaml = base + "policy: " + string(policy) + "\n"
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	}
	write()
	m.cli(t, 3, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "exclusions")
	var draft plan.Plan
	if json.Unmarshal([]byte(readFile(t, m.file("exclusions/plan.json"))), &draft) != nil {
		t.Fatal("invalid draft")
	}
	for _, o := range draft.Objects {
		for i, e := range excluded {
			if e.ObjectID == o.StableID {
				if o.Exclusion == nil || o.Exclusion.Approved {
					t.Fatal("exclusion needs a separate approval")
				}
				excluded[i].Hash = o.Exclusion.Hash
			}
		}
	}
	write()
	code := 0
	if prereq {
		code = 3
	}
	m.cli(t, code, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "approved")
	if json.Unmarshal([]byte(readFile(t, m.file("approved/plan.json"))), &m.plan) != nil || m.plan.Executable == prereq || len(m.plan.Tables()) != tables {
		t.Fatal("invalid approved data plan")
	}
	f.hash = m.plan.PlanHash
	t.Logf("SQL Server %s, plan v%d, DM8 profile %s", m.plan.Source.ProductVersion, m.plan.FormatVersion, m.plan.Target.ProfileID)
	m.proof = `{"format_version":1,"level":"frozen_writes","epoch":"NEVER_LOG freeze 37","database":"prog35","server_fingerprint":"` + m.plan.Source.ServerFingerprint + `","frozen_at":"2025-01-01T00:00:00Z","writes_stopped":true,"transactions_drained":true,"schema_frozen":true}`
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
}

func (f *programFixture) loadData(t *testing.T) {
	t.Helper()
	m := f.data
	var header capture.Header
	out := m.cli(t, 0, "capture", "--plan", "approved/plan.json", "--expected-plan-hash", m.plan.PlanHash, "--freeze-evidence", "freeze.json", "--out", "capture.json")
	if json.Unmarshal([]byte(out), &header) != nil || header.Status != "captured" || header.PlanHash != m.plan.PlanHash {
		t.Fatal("no sealed capture")
	}
	m.hash = header.CaptureHash
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
}

func (f *programFixture) terminal(t *testing.T, code int, prompt, reply string, args ...string) {
	t.Helper()
	o := f.bin.RunTTY(t, f.dir, f.env, prompt, reply, append([]string{"prog"}, args...)...)
	f.data.safe(t, o.Stdout+o.Stderr)
	if o.Code != code || !strings.Contains(o.Stderr, prompt) {
		t.Fatalf("terminal %s expected %d, got %d (%s)", args[0], code, o.Code, o.Stderr)
	}
}

func (f *programFixture) operator(t *testing.T, code int, args ...string) testkit.Output {
	t.Helper()
	o := f.bin.RunIn(t, f.dir, f.env, append([]string{"prog"}, args...)...)
	f.data.safe(t, o.Stdout+o.Stderr)
	if o.Code != code {
		t.Fatalf("%s expected %d, got %d (%s)", args[0], code, o.Code, o.Stderr)
	}
	return o
}

func (f *programFixture) deployment() []string {
	args := []string{"deploy", "--run-dir", "run", "--expected-prog-plan-hash", f.plan.Hash, "--trusted-signer", f.signer}
	if f.offline {
		args = append(args, "--package", "offline")
	}
	return args
}

func (f *programFixture) bundle(t *testing.T) {
	t.Helper()
	v := f.run(t, 0, "bundle", "--trusted-signer", f.signer)
	raw := []byte(readFile(t, f.data.file("prog/prog-plan.json")))
	f.data.safe(t, string(raw))
	for _, marker := range []string{"samples/rows.enc", "sample-approval-description", "ciphertext_sha256", "private_key", "secret_scan", "test_result_hash", "test_file_sha256", "call: {arguments:"} {
		if strings.Contains(string(raw), marker) {
			t.Fatal("private review material in deployment plan")
		}
	}
	var p deploy.Plan
	if artifact.Decode(raw, &p) != nil || p.Hash != v["prog_plan_hash"] || p.PlanHash != f.hash || p.Check(raw, p.Hash) != nil || len(p.Units) != 2 || p.Ordered()[0].Name != "fn_net" || p.Ordered()[1].Name != "fn_total" {
		t.Fatal("incomplete or incorrectly ordered plan")
	}
	f.plan = p
}
