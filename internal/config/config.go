// Package config reads migration policy without putting credentials into it.
package config

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

type Config struct {
	FormatVersion int          `yaml:"format_version"`
	Source        Source       `yaml:"source"`
	Target        Target       `yaml:"target"`
	Policy        Policy       `yaml:"policy"`
	Verification  Verification `yaml:"verification"`
	Limits        Limits       `yaml:"limits"`
	Security      Security     `yaml:"security"`
	Programs      *Programs    `yaml:"programs"`
}

type Source struct {
	Kind            string `yaml:"kind"`
	Credential      `yaml:",inline"`
	Schemas         []string      `yaml:"schemas"`
	ExpectedObjects []catalog.Key `yaml:"expected_objects"`
	CAFile          string        `yaml:"ca_file"`
	AuditFile       string        `yaml:"audit_file"`
}

type Target struct {
	Kind           string `yaml:"kind"`
	Credential     `yaml:",inline"`
	Namespace      string          `yaml:"namespace"`
	SchemaMappings []SchemaMapping `yaml:"schema_mappings"`
	ProfileFile    string          `yaml:"profile_file"`
	CAFile         string          `yaml:"ca_file"`
}

type Policy struct {
	ViewOverrides      []ViewOverride      `yaml:"view_overrides" json:"view_overrides,omitempty"`
	Consistency        string              `yaml:"consistency" json:"consistency"`
	ExistingObjects    string              `yaml:"existing_objects" json:"existing_objects"`
	Unsupported        string              `yaml:"unsupported" json:"unsupported"`
	AllowLossy         bool                `yaml:"allow_lossy" json:"allow_lossy"`
	Views              string              `yaml:"views" json:"views"`
	NoStableKey        string              `yaml:"no_stable_key" json:"no_stable_key"`
	FailFast           bool                `yaml:"fail_fast" json:"fail_fast"`
	AutoTakeover       bool                `yaml:"auto_takeover" json:"auto_takeover"`
	TypeApprovals      []string            `yaml:"type_approvals" json:"type_approvals,omitempty"`
	Transformations    []Transformation    `yaml:"transformations" json:"transformations,omitempty"`
	PrefixApproval     *Approval           `yaml:"prefix_approval" json:"prefix_approval,omitempty"`
	Exclusions         []Exclusion         `yaml:"exclusions" json:"exclusions,omitempty"`
	StructureApprovals []StructureApproval `yaml:"structure_approvals" json:"structure_approvals,omitempty"`
}

type Verification struct {
	Views       string `yaml:"views" json:"views,omitempty"`
	Level       string `yaml:"level" json:"level"`
	ContentMode string `yaml:"content_mode" json:"content_mode"`
	SourceProof string `yaml:"source_proof" json:"source_proof"`
	BucketBits  int    `yaml:"bucket_bits" json:"bucket_bits"`
}

type Limits struct {
	Workers             int   `yaml:"workers"`
	BatchRows           int   `yaml:"batch_rows"`
	BatchBytes          int64 `yaml:"batch_bytes"`
	ChunkTargetRows     int   `yaml:"chunk_target_rows"`
	ChunkMaxBytes       int64 `yaml:"chunk_max_bytes"`
	MemoryBudgetBytes   int64 `yaml:"memory_budget_bytes"`
	SortMemoryBytes     int64 `yaml:"sort_memory_bytes"`
	TempDiskBudgetBytes int64 `yaml:"temp_disk_budget_bytes"`
	MaxValueBytes       int64 `yaml:"max_value_bytes"`
	MaxRowBytes         int64 `yaml:"max_row_bytes"`
	RetryMaxAttempts    int   `yaml:"retry_max_attempts"`
	RetryBudgetSeconds  int   `yaml:"retry_budget_seconds"`
}

type Security struct {
	TLSVerify                    bool   `yaml:"tls_verify"`
	LogRowValues                 bool   `yaml:"log_row_values"`
	StateDir                     string `yaml:"state_dir"`
	SpoolDir                     string `yaml:"spool_dir"`
	SensitiveArtifactsEncryption string `yaml:"sensitive_artifacts_encryption"`
	EncryptionKeyEnv             string `yaml:"encryption_key_env"`
}

func defaults() Config {
	return Config{
		Policy: Policy{
			Consistency: "frozen_writes", ExistingObjects: "fail", Unsupported: "fail",
			Views: sqlsyntax.Grammar, NoStableKey: "table_spool", FailFast: true,
		},
		Verification: Verification{
			Level: "full", ContentMode: "sorted_row_digest_multiset", SourceProof: "independent_scan", BucketBits: 8,
		},
		Limits: Limits{
			Workers: 2, BatchRows: 500, BatchBytes: 4 << 20, ChunkTargetRows: 20000, ChunkMaxBytes: 256 << 20,
			MemoryBudgetBytes: 512 << 20, SortMemoryBytes: 32 << 20, TempDiskBudgetBytes: 50 << 30,
			MaxValueBytes: 8 << 20, MaxRowBytes: 16 << 20,
			RetryMaxAttempts: 5, RetryBudgetSeconds: 120,
		},
		Security: Security{
			TLSVerify: true, StateDir: "./private_state", SpoolDir: "./private_spool",
			SensitiveArtifactsEncryption: "required", EncryptionKeyEnv: "MIGRATE_ARTIFACT_KEY",
		},
	}
}

// Load accepts exactly one bounded YAML document. Parser errors can contain
// credential literals, so no raw decoder or filesystem error crosses this API.
func Load(path string) (Config, error) { return load(path, online) }

// LoadOffline keeps the approved source scope but never resolves a source
// secret on the import machine. Target credentials are checked as usual.
func LoadOffline(path string) (Config, error) { return load(path, offline) }

// access says which secrets a command may resolve.
type access int

const (
	online            access = iota // source and target
	offline                         // target only
	sandbox                         // sandbox, optionally with a twin
	twinOnly                        // the source twin alone
	programSource                   // approved source reference and sandbox
	programSourceOnly               // approval or source diagnosis, no target accounts
)

func load(path string, secrets access) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, errors.New("cannot open configuration")
	}
	defer f.Close()
	const maxSize = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(data) > maxSize {
		return Config{}, errors.New("cannot read configuration within 1 MiB")
	}
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if dec.Decode(&doc) != nil || dec.Decode(new(yaml.Node)) != io.EOF || !validNodes(&doc) {
		return Config{}, errors.New("expected one YAML document without null, float, alias or merge values")
	}
	c := defaults()
	dec = yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if dec.Decode(&c) != nil {
		return Config{}, errors.New("invalid, unknown or duplicate configuration field")
	}
	if err := c.validate(filepath.Dir(path), secrets); err != nil {
		return Config{}, err
	}
	return c, nil
}

// YAML otherwise silently truncates fractional values assigned to Go integers
// and treats explicit null as an omitted field even for safety settings.
func validNodes(n *yaml.Node) bool {
	switch n.ShortTag() {
	case "!!null", "!!float", "!!merge":
		return false
	}
	if n.Kind == yaml.AliasNode {
		return false
	}
	for _, child := range n.Content {
		if !validNodes(child) {
			return false
		}
	}
	return true
}

func (c *Config) validate(dir string, secrets access) error {
	if c.FormatVersion != 1 {
		return errors.New("expected format_version 1")
	}
	if c.Source.Kind != "sqlserver" && c.Source.Kind != "postgresql" {
		return errors.New("invalid source.kind")
	}
	seen := make(map[string]bool)
	for _, name := range c.Source.Schemas {
		if strings.TrimSpace(name) == "" {
			return errors.New("empty source schema")
		}
		if seen[name] {
			return errors.New("duplicate source schema")
		}
		seen[name] = true
	}
	for _, path := range []*string{&c.Source.CAFile, &c.Source.AuditFile, &c.Target.CAFile, &c.Target.ProfileFile} {
		if *path != "" && !filepath.IsAbs(*path) {
			*path = filepath.Join(dir, *path)
		}
	}
	switch c.Target.Kind {
	case "dm8", "kingbasees", "oceanbase_mysql":
	default:
		return errors.New("invalid target.kind")
	}
	if strings.TrimSpace(c.Target.Namespace) == "" {
		return errors.New("missing target.namespace")
	}
	if secrets == programSource || secrets == programSourceOnly {
		if err := c.Source.Credential.locate(dir); err != nil {
			return err
		}
	} else if secrets != online {
		if c.Source.withhold() != nil {
			return errCredential
		}
	} else if err := c.Source.Credential.validate(dir); err != nil {
		return err
	}
	if secrets == sandbox || secrets == twinOnly || secrets == programSource || secrets == programSourceOnly {
		if c.Target.withhold() != nil {
			return errCredential
		}
	} else if err := c.Target.Credential.validate(dir); err != nil {
		return err
	}
	if err := c.Programs.validate(dir, c.Target.Namespace, secrets); err != nil {
		return err
	}
	if err := c.Policy.loadOverrides(dir); err != nil {
		return err
	}
	p := c.Policy
	if p.AllowLossy {
		return errors.New("policy.allow_lossy must be false: lossy changes require individual approvals")
	}
	if err := p.NormalizeTransformations(); err != nil {
		return err
	}
	if err := c.NormalizeScope(); err != nil {
		return err
	}
	slices.Sort(p.TypeApprovals)
	for i, hash := range p.TypeApprovals {
		if _, err := hex.DecodeString(hash); err != nil || len(hash) != 64 || hash != strings.ToLower(hash) || i > 0 && hash == p.TypeApprovals[i-1] {
			return errors.New("policy.type_approvals requires distinct lowercase SHA-256 digests")
		}
	}
	if (p.Consistency != "frozen_writes" && p.Consistency != "immutable_source") ||
		p.ExistingObjects != "fail" || p.Unsupported != "fail" || p.AutoTakeover ||
		p.Views != sqlsyntax.Grammar || (p.NoStableKey != "table_spool" && p.NoStableKey != "table_generation") {
		return errors.New("unsupported migration policy")
	}
	v := c.Verification
	if (v.Views != "" && v.Views != "compiled" && v.Views != "result_validated") || (v.Level != "full" && v.Level != "sampled") || v.ContentMode != "sorted_row_digest_multiset" ||
		v.SourceProof != "independent_scan" || v.BucketBits < 1 || v.BucketBits > 16 {
		return errors.New("unsupported verification settings")
	}
	l := c.Limits
	if l.Workers < 1 || l.BatchRows < 1 || l.BatchBytes < 1 || l.ChunkTargetRows < 1 ||
		l.ChunkMaxBytes < 1 || l.MemoryBudgetBytes < 1 || l.SortMemoryBytes < 1 ||
		l.TempDiskBudgetBytes < 1 || l.MaxValueBytes < 1 || l.MaxRowBytes < 1 ||
		l.RetryMaxAttempts < 1 || l.RetryBudgetSeconds < 1 {
		return errors.New("limits must be positive")
	}
	if int64(l.RetryBudgetSeconds) > (1<<63-1)/int64(time.Second) {
		return errors.New("retry_budget_seconds exceeds the supported duration")
	}
	s := c.Security
	if !s.TLSVerify || s.LogRowValues || s.SensitiveArtifactsEncryption != "required" ||
		!envName.MatchString(s.EncryptionKeyEnv) || strings.TrimSpace(s.StateDir) == "" || strings.TrimSpace(s.SpoolDir) == "" {
		return errors.New("invalid or unsafe security settings")
	}
	if !filepath.IsAbs(s.SpoolDir) {
		c.Security.SpoolDir = filepath.Join(dir, s.SpoolDir)
	}
	return nil
}
