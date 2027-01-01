package config_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/config"
)

const minimal = `format_version: 1
source: {kind: postgresql, dsn_env: DBARK_TEST_SOURCE}
target: {kind: dm8, dsn_env: DBARK_TEST_TARGET, namespace: fresh}
`

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaultsAndReferences(t *testing.T) {
	path := write(t, filepath.Join(t.TempDir(), "config.yaml"), minimal)
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, s := c.Policy, c.Security
	if p.ExistingObjects != "fail" || p.Unsupported != "fail" || p.AllowLossy || p.AutoTakeover || !p.FailFast ||
		p.Consistency != "frozen_writes" || p.NoStableKey != "table_spool" ||
		c.Verification.Level != "full" || c.Verification.SourceProof != "independent_scan" ||
		!s.TLSVerify || s.LogRowValues || s.SensitiveArtifactsEncryption != "required" ||
		c.Limits.TempDiskBudgetBytes != 50<<30 || c.Limits.ChunkMaxBytes != 256<<20 ||
		c.Limits.MaxRowBytes != 16<<20 || c.Limits.SortMemoryBytes != 32<<20 {
		t.Fatal("unsafe or unexpected defaults")
	}
	t.Setenv("DBARK_TEST_SOURCE", "")
	if _, err := c.Source.Resolve(); err == nil {
		t.Fatal("empty environment reference resolved")
	}
	t.Setenv("DBARK_TEST_SOURCE", "synthetic")
	if got, err := c.Source.Resolve(); err != nil || got != "synthetic" {
		t.Fatal("failed to resolve environment reference")
	}
}

func TestPlannedSampleKeepsIndependentProof(t *testing.T) {
	c, err := config.Load(write(t, filepath.Join(t.TempDir(), "config.yaml"), minimal+"verification: {level: sampled}\n"))
	if err != nil || c.Verification.Level != "sampled" || c.Verification.SourceProof != "independent_scan" || c.Verification.BucketBits != 8 {
		t.Fatal("sampled rehearsal lost the independent source proof", err)
	}
}

func TestInvalidConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, input := range []string{
		"", "{}", "invalid yaml: [", minimal + "---\n{}",
		minimal + strings.Repeat("#", 1<<20), minimal + "policy: &p [*p]",
		minimal + "other: 1", minimal + "security: {tls_verfy: true}",
		minimal + "policy: {allow_lossy: true, allow_lossy: false}",
		minimal + "policy: {allow_lossy: true}", minimal + "policy: {allow_lossy: yes}",
		minimal + "policy: {auto_takeover: true}", minimal + "policy: {existing_objects: drop}",
		minimal + "security: {tls_verify: false}", minimal + "security: {log_row_values: true}",
		minimal + "security: {sensitive_artifacts_encryption: none}",
		minimal + "verification: {bucket_bits: 0}", minimal + "verification: {level: null}",
		minimal + "verification: {level: none}", minimal + "verification: {level: sampled, source_proof: receipts}",
		minimal + "policy: {consistency: live_snapshot}",
		minimal + "limits: {retry_max_attempts: 0}", minimal + "limits: {retry_budget_seconds: 0}",
		minimal + "limits: {max_row_bytes: 0}", minimal + "limits: {chunk_max_bytes: -1}",
		minimal + "limits: {sort_memory_bytes: 0}",
		minimal + "limits: {retry_budget_seconds: 9223372037}",
		minimal + "limits: {workers: -1}", minimal + "limits: {batch_rows: 1.5}",
		minimal + "limits: {workers: 184467440737095516161}", minimal + "limits: {workers: .NaN}",
		strings.Replace(minimal, "format_version: 1", "format_version: 2", 1),
		strings.Replace(minimal, "kind: postgresql", "kind: unsupported", 1),
		strings.Replace(minimal, "dsn_env: DBARK_TEST_TARGET", "dsn: 'dm://DO_NOT_ECHO'", 1),
		strings.Replace(minimal, "DBARK_TEST_SOURCE", "'postgres://DO_NOT_ECHO'", 1),
		strings.Replace(minimal, "DBARK_TEST_SOURCE", "DBARK_TEST_SOURCE, dsn_file: private", 1),
		strings.Replace(minimal, ", dsn_env: DBARK_TEST_SOURCE", "", 1),
	} {
		_, err := config.Load(write(t, path, input))
		if err == nil || strings.Contains(err.Error(), "DO_NOT_ECHO") {
			t.Errorf("expected sanitized rejection of %.160q, got %v", input, err)
		}
	}
}

func TestIndependentResourceLimits(t *testing.T) {
	c, err := config.Load(write(t, filepath.Join(t.TempDir(), "config.yaml"), minimal+
		"limits: {batch_rows: 2, batch_bytes: 4096, chunk_target_rows: 7, chunk_max_bytes: 16384, max_row_bytes: 1024, sort_memory_bytes: 1048576}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Limits.BatchBytes != 4096 || c.Limits.BatchRows != 2 || c.Limits.ChunkTargetRows != 7 ||
		c.Limits.ChunkMaxBytes != 16384 || c.Limits.MaxRowBytes != 1024 || c.Limits.SortMemoryBytes != 1048576 {
		t.Fatal("independent limits changed the batch or chunk row counts")
	}
}

func TestPrivateFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file permissions")
	}
	dir := t.TempDir()
	path := write(t, filepath.Join(dir, "config.yaml"), strings.Replace(minimal, "dsn_env: DBARK_TEST_SOURCE", "dsn_file: secret", 1))
	if _, err := config.Load(path); err == nil {
		t.Fatal("accepted missing file")
	}
	secret := write(t, filepath.Join(dir, "secret"), "synthetic\r\n")
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.Source.Resolve(); err != nil || got != "synthetic" {
		t.Fatal("failed to resolve private file relative to configuration")
	}
	if err := os.Chmod(secret, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Source.Resolve(); err == nil {
		t.Fatal("ignored permission change after validation")
	}
	if _, err := config.Load(path); err == nil {
		t.Fatal("accepted world-readable credentials")
	}
	if err := os.Remove(secret); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, secret); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err == nil {
		t.Fatal("accepted credential symlink")
	}
}

func TestTypeApprovals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approval.yaml")
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	load := func(hashes string) (config.Config, error) {
		return config.Load(write(t, path, minimal+"policy: {type_approvals: ["+hashes+"]}\n"))
	}
	c, err := load(b + ", " + a)
	if err != nil || len(c.Policy.TypeApprovals) != 2 || c.Policy.TypeApprovals[0] != a || c.Policy.TypeApprovals[1] != b {
		t.Fatal("approval order not normalized")
	}
	for _, invalid := range []string{"all", a[:63], strings.ToUpper(a), a + ", " + a, strings.Repeat("z", 64)} {
		if _, err := load(invalid); err == nil {
			t.Error("invalid approval admitted")
		}
	}
}

func TestTransformationRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migration.yaml")
	id := strings.Repeat("a", 64)
	a := "{table_id: " + id + ", column_ordinal: 3, rule: time_truncate_microseconds_v1, approval_ref: CHANGE-9}"
	b := strings.Replace(a, "ordinal: 3", "ordinal: 1", 1)
	load := func(list string) (config.Config, error) {
		return config.Load(write(t, path, minimal+"policy: {transformations: ["+list+"]}\n"))
	}
	if c, err := load(a + "," + b); err != nil || len(c.Policy.Transformations) != 2 || c.Policy.Transformations[0].Column != 1 {
		t.Fatal("draft rejected or not sorted", err)
	}
	for _, bad := range []string{a + "," + a, strings.Replace(a, id, "all", 1), strings.Replace(a, "ordinal: 3", "ordinal: 0", 1),
		strings.Replace(a, "CHANGE-9", "''", 1), strings.Replace(a, "}", ", approval_hash: bad}", 1),
		strings.Replace(a, "}", ", approved: true}", 1), strings.Replace(a, "}", ", sql: NEVER_LOG}", 1)} {
		if _, err := load(bad); err == nil || strings.Contains(err.Error(), "NEVER_LOG") {
			t.Fatal("unsafe transformation request accepted or leaked")
		}
	}
}

func TestScopeConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scope.yaml")
	id := strings.Repeat("a", 64)
	table := "{schema: s, kind: table, name: 'a.b'}"
	mapping := "{source: s, prefix: s_}"
	exclude := "{object_id: " + id + ", reason: 'manual deployment', approval_ref: EXC-13}"
	load := func(keys, mappings, prefix, exclusions string) (config.Config, error) {
		input := `format_version: 1
source: {kind: sqlserver, dsn_env: SOURCE, expected_objects: [` + keys + `]}
target: {kind: dm8, dsn_env: TARGET, namespace: NS, schema_mappings: [` + mappings + `]}
policy: {prefix_approval: {` + prefix + `}, exclusions: [` + exclusions + `]}
`
		return config.Load(write(t, path, input))
	}
	const ref = "approval_ref: MAP-13"
	c, err := load(table+", {schema: a, kind: index, parent: t, name: k}", mapping+", {source: a, prefix: a_}", ref, exclude)
	if err != nil || c.Source.ExpectedObjects[0].Parent != "t" || c.Source.ExpectedObjects[1].Name != "a.b" ||
		c.Target.SchemaMappings[0].Source != "a" || c.Policy.PrefixApproval.Ref != "MAP-13" ||
		c.Policy.Exclusions[0].ObjectID != id || c.Policy.Exclusions[0].Ref != "EXC-13" {
		t.Fatal("scope not normalized", err)
	}
	if c, err := load("", "", ref, ""); err != nil || c.Source.ExpectedObjects == nil {
		t.Fatal("explicit empty checklist lost", err)
	}
	for _, bad := range [][4]string{
		{table + "," + table, mapping, ref, exclude},
		{"{schema: a, kind: index, name: ix}", mapping, ref, exclude},
		{"{kind: table, name: NEVER_LOG}", mapping, ref, exclude},
		{table, mapping + "," + mapping, ref, exclude},
		{table, "{source: s, prefix: 'x '}", ref, exclude},
		{table, "{source: s, target: NEVER_LOG}", ref, exclude},
		{table, mapping, "approval_ref: 'bad ref'", exclude},
		{table, mapping, ref + ", approval_hash: NEVER_LOG", exclude},
		{table, mapping, ref, exclude + "," + exclude},
		{table, mapping, ref, strings.Replace(exclude, id, "all", 1)},
		{table, mapping, ref, strings.Replace(exclude, "manual deployment", "   ", 1)},
		{table, mapping, ref, strings.Replace(exclude, "manual deployment", strings.Repeat("字", 171), 1)},
		{table, mapping, ref, strings.Replace(exclude, "EXC-13", "''", 1)},
		{table, mapping, ref, strings.Replace(exclude, "}", ", approval_hash: "+strings.ToUpper(id)+"}", 1)},
		{table, mapping, ref, strings.Replace(exclude, "}", ", approved: true}", 1)},
	} {
		if _, err := load(bad[0], bad[1], bad[2], bad[3]); err == nil || strings.Contains(err.Error(), "NEVER_LOG") {
			t.Error("invalid scope accepted or leaked")
		}
	}
}

func TestOfflineOnlySkipsTheSourceSecret(t *testing.T) {
	path := filepath.Join(t.TempDir(), "offline.yaml")
	for _, cred := range []string{"", ", dsn_file: missing-source"} {
		write(t, path, strings.Replace(minimal, ", dsn_env: DBARK_TEST_SOURCE", cred, 1))
		if _, err := config.Load(path); err == nil {
			t.Fatal("online config lost credential enforcement")
		}
		c, err := config.LoadOffline(path)
		if err != nil || c.Source.Credential != (config.Credential{}) || c.Target.Env != "DBARK_TEST_TARGET" {
			t.Fatal("offline credential handling", err)
		}
	}
	write(t, path, strings.Replace(minimal, "dsn_env: DBARK_TEST_TARGET", "dsn_file: missing-target", 1))
	if _, err := config.LoadOffline(path); err == nil {
		t.Fatal("accepted an invalid target secret")
	}
}
