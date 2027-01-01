//go:build dm8 || kingbasees || oceanbase

package main_test

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

type crossFixture struct {
	db                                                     testkit.Database
	bin                                                    testkit.Binary
	sourceDSN, schema, target, profile, namespace, dsn, ca string
}

func (f crossFixture) migration(t *testing.T) *migration {
	t.Helper()
	path, err := filepath.Abs("../../evidence/" + f.profile + "/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	m := &migration{db: f.db, bin: f.bin, dir: t.TempDir(), env: []string{"SRC8=" + f.sourceDSN, "DST8=" + f.dsn}}
	m.yaml = fmt.Sprintf(`format_version: 1
source:
  kind: %s
  dsn_env: SRC8
  ca_file: '%s'
  schemas: [%s]
target: {kind: %s, namespace: %s, dsn_env: DST8, ca_file: '%s', profile_file: '%s', schema_mappings: [{source: %s}]}
limits: {chunk_target_rows: 2, workers: 1, batch_rows: 1}
verification: {level: full}
security: {encryption_key_env: KEY8, spool_dir: scratch}
`, f.db.Kind, f.db.CAFile, f.schema, f.target, f.namespace, f.ca, path, f.schema)
	var key [32]byte
	rand.Read(key[:])
	t.Setenv("KEY8", base64.StdEncoding.EncodeToString(key[:]))
	m.private = []string{"postgresql://", "oceanbase://", "kingbase://", "中文🧪", os.Getenv("KEY8"), string(key[:]), "00112233-4455-6677-8899-aabbccddeeff", "00ff0100"}
	if u, err := url.Parse(f.dsn); err == nil && u.User != nil {
		if pwd, ok := u.User.Password(); ok && pwd != "" {
			m.private = append(m.private, pwd)
		}
	}
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	return m
}

func (m *migration) crossInspect(t *testing.T) catalog.Inventory {
	t.Helper()
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	inv, err := catalog.Read(m.file("inv.json"))
	if err != nil || !inv.Complete || inv.Discovery == nil || inv.Source.Kind != m.db.Kind {
		t.Fatal("cross route inventory", err)
	}
	return inv
}

func (m *migration) crossPlan(t *testing.T, name string) plan.Plan {
	t.Helper()
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	result := m.bin.RunIn(t, m.dir, m.env, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", name)
	m.safe(t, result.Stdout+result.Stderr)
	var header struct {
		Hash string `json:"plan_hash"`
	}
	if (result.Code != 0 && result.Code != 3) || json.Unmarshal([]byte(result.Stdout), &header) != nil || header.Hash == "" {
		t.Fatal("plan", result)
	}
	p, err := plan.Read(m.file(name+"/plan.json"), header.Hash)
	if err != nil || p.Executable != (result.Code == 0) || p.Source.Kind != m.db.Kind ||
		!(p.FormatVersion == plan.CrossVersion && (p.Rules == plan.SQLServerKingbaseRules || p.Rules == plan.PostgresDM8Rules) ||
			p.FormatVersion == plan.OceanBaseVersion && plan.IsOceanBase(p.Rules)) {
		t.Fatal("cross route approval", err)
	}
	return p
}

func (m *migration) crossApprove(t *testing.T, inv catalog.Inventory, requests ...config.StructureApproval) {
	t.Helper()
	base := m.yaml
	var hashes []string
	for _, step := range []string{"review", "approved"} {
		approvals, err := json.Marshal(append([]config.StructureApproval{}, requests...))
		if err != nil {
			t.Fatal(err)
		}
		m.yaml = base + "policy: {no_stable_key: table_spool, type_approvals: [" + strings.Join(hashes, ",") + "], structure_approvals: " + string(approvals) + "}\n"
		p := m.crossPlan(t, step)
		for _, o := range p.Objects {
			if o.Decision == plan.Auto {
				continue
			}
			if step == "approved" || o.Decision != plan.OverrideRequired {
				t.Fatalf("unexpected %s %s refusal %s, %v (%v, %v)", o.Kind, o.Name, o.Decision, o.Reasons, p.Blockers, p.Target.Missing)
			}
			for _, r := range o.Reasons {
				if r != "structure_approval_required" && r != "type_behavior_approval_required" {
					t.Fatal("unexpected gate", r)
				}
			}
			if o.TypeApprovalHash != "" {
				hashes = append(hashes, o.TypeApprovalHash)
			}
			for _, c := range o.Changes {
				i := slices.IndexFunc(requests, func(a config.StructureApproval) bool {
					return c.ObjectID == a.ObjectID && c.Column == a.Column && c.Action == a.Action
				})
				if i < 0 || len(c.Hash) != 64 {
					t.Fatal("unrequested structural change", c.Action)
				}
				requests[i].Hash = c.Hash
			}
		}
		if step == "approved" {
			if !p.Executable {
				t.Fatal("blocked", p.Blockers, p.Target.Missing)
			}
			m.plan = p
		}
	}
	m.crossFreeze(t, inv)
}

func (m *migration) crossFreeze(t *testing.T, inv catalog.Inventory) {
	t.Helper()
	m.proof = `{"format_version":1,"level":"frozen_writes","epoch":"NEVER_LOG freeze 29","database":"` + inv.Source.Database + `","server_fingerprint":"` + inv.Source.ServerFingerprint + `","frozen_at":"2026-01-01T00:00:00Z","writes_stopped":true,"transactions_drained":true,"schema_frozen":true}`
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	if len(m.plan.Generators()) > 0 {
		m.pgFreezeSequences(t)
	}
}

func (m *migration) crossBasic(t *testing.T) {
	t.Helper()
	inv := m.crossInspect(t)
	m.crossApprove(t, inv)
	if len(m.plan.Tables()) != 2 || len(m.plan.Policy.TypeApprovals) != 1 {
		t.Fatal("unexpected basic scope or missing type disclosure")
	}
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	m.planForResume(t)
	r := m.verify(t, 0)
	if r.Coverage.Matched != 2 || !r.Coverage.ExactTargetScope || !r.ReadyForCutover {
		t.Fatal("incomplete verification")
	}
}
