// Package capture binds a frozen SQL Server source to an approved plan.
// Key boundaries and transfer digests live only in the encrypted payload.
package capture

import (
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/failure"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/spool"
)

const (
	FormatVersion     = 6
	budgetVersion     = 5
	packageVersion    = 4
	directVersion     = 3
	generatorVersion  = 2
	LegacyEncoding    = "sqlserver_basic_v1"
	Encoding          = "sqlserver_core_v2"
	TransformEncoding = "sqlserver_transform_v3"
	maxFile           = 64 << 20
)

var (
	ErrFreeze = errors.New("frozen source evidence is missing, expired or inconsistent")
	ErrValue  = errors.New("source value outside the approved contract")
	ErrLimit  = failure.ErrLimit
)

type Freeze struct {
	FormatVersion     int               `json:"format_version"`
	Level             string            `json:"level"`
	ServerFingerprint string            `json:"server_fingerprint"`
	Database          string            `json:"database"`
	Description       string            `json:"epoch"`
	FrozenAt          time.Time         `json:"frozen_at"`
	ValidUntil        *time.Time        `json:"valid_until,omitempty"`
	WritesStopped     bool              `json:"writes_stopped"`
	Drained           bool              `json:"transactions_drained"`
	SchemaFrozen      bool              `json:"schema_frozen"`
	GeneratorsFrozen  bool              `json:"generators_frozen,omitempty"`
	SequenceUsage     map[string]string `json:"sequence_usage,omitempty"`
	AuditID           string            `json:"audit_id,omitempty"`
}

type Epoch struct {
	Evidence       Freeze     `json:"evidence"`
	EvidenceHash   string     `json:"evidence_hash"`
	SourceIdentity string     `json:"source_identity"`
	DriverSHA256   string     `json:"driver_sha256"`
	Positions      []Position `json:"generator_positions,omitempty"`
	Audit          *Audit     `json:"audit,omitempty"`
}

type Manifest struct {
	Views         []ViewProof    `json:"view_proofs,omitempty"`
	FormatVersion int            `json:"format_version"`
	Encoding      string         `json:"encoding_version"`
	PlanHash      string         `json:"plan_hash"`
	Epoch         Epoch          `json:"source_epoch"`
	Tables        []Table        `json:"tables"`
	Archive       *Archive       `json:"archive,omitempty"`
	Generators    []Continuation `json:"generators,omitempty"`

	// The package authenticates this timestamp outside the capture hash.
	// Preserve it when reissuing the public header after a lost response.
	sealedAt time.Time
}

func versionFor(p plan.Plan) int {
	if p.FormatVersion < plan.GeneratorVersion {
		return 1
	}
	if p.FormatVersion < plan.DirectVersion {
		return generatorVersion
	}
	if p.FormatVersion < plan.PackageVersion {
		return directVersion
	}
	if p.FormatVersion < plan.BudgetVersion {
		return packageVersion
	}
	if p.FormatVersion < plan.ViewVersion {
		return budgetVersion
	}
	return FormatVersion
}

// Whole attests to the original unordered rows, including multiplicity.
// It contains no batch IDs, ordinals or synthetic source predicates.
type Whole struct {
	Strategy string `json:"strategy"`
	Digest   string `json:"source_multiset_digest"`
}

type Table struct {
	ID          string   `json:"table_id"`
	Rows        int64    `json:"rows"`
	Chunks      []Chunk  `json:"chunks,omitempty"`
	Whole       *Whole   `json:"whole_table,omitempty"`
	SpoolDigest string   `json:"source_spool_digest,omitempty"`
	Preflight   []Domain `json:"value_preflight,omitempty"`
	Sizes       *Sizes   `json:"size_preflight,omitempty"`
}

// Domain records the exhaustive value check in the sealed manifest. It
// deliberately contains no sample, minimum or maximum business value.
type Domain struct {
	Column       int    `json:"column_ordinal"`
	Checked      int64  `json:"checked"`
	NonNull      int64  `json:"non_null"`
	Decision     string `json:"decision"`
	Narrowing    bool   `json:"structural_narrowing,omitempty"`
	ApprovalHash string `json:"approval_hash,omitempty"`
	Affected     int64  `json:"affected_rows,omitempty"`
}

func domains(o plan.Entry) []Domain {
	var out []Domain
	for _, m := range o.Mappings {
		d := Domain{Column: m.Column, Decision: "exact", Narrowing: m.Narrowing}
		if m.Transform != nil {
			d.Decision, d.ApprovalHash = "approved_transform", m.Transform.ApprovalHash
		}
		out = append(out, d)
	}
	return out
}

func EncodingFor(rules string) string {
	switch rules {
	case plan.SQLServerKingbaseRules, plan.PostgresDM8Rules, plan.SQLServerOceanBaseRules, plan.PostgresOceanBaseRules:
		return rules
	case plan.KingbaseStructureRules:
		return "postgresql_structure_v3"
	case plan.KingbaseTypesRules:
		return "postgresql_types_v2"
	case plan.KingbaseRules:
		return "postgresql_basic_v1"
	case plan.LegacyRules:
		return LegacyEncoding
	case plan.Rules:
		return Encoding
	case plan.TransformRules:
		return TransformEncoding
	}
	return ""
}

func (t Table) checked(o plan.Entry) bool {
	if len(t.Preflight) != len(o.Mappings) {
		return false
	}
	for i, want := range domains(o) {
		d := t.Preflight[i]
		m := o.Mappings[i]
		if d.Checked != t.Rows || d.NonNull < 0 || d.NonNull > d.Checked ||
			!m.Canonical.Nullable && d.NonNull != d.Checked || d.Affected < 0 || d.Affected > d.NonNull ||
			m.Transform == nil && d.Affected != 0 || m.Transform != nil && (!m.Transform.Approved || m.Transform.ApprovalHash == "") {
			return false
		}
		want.Checked, want.NonNull, want.Affected = d.Checked, d.NonNull, d.Affected
		if want != d {
			return false
		}
	}
	return true
}

// Nil endpoints represent -infinity and +infinity. The lower endpoint is
// exclusive and the upper endpoint inclusive. Neither requires +/-1.
type Chunk struct {
	ID      string `json:"chunk_id"`
	After   *int64 `json:"after,omitempty"`
	Through *int64 `json:"through,omitempty"`
	Rows    int64  `json:"rows"`
	Digest  string `json:"digest"`
}

func chunkID(table string, ordinal int, chunk Chunk) (string, error) {
	chunk.ID = ""
	return artifact.Hash(struct {
		Table   string `json:"table_id"`
		Ordinal int    `json:"ordinal"`
		Chunk
	}{table, ordinal, chunk})
}

func (m Manifest) Hash() (string, error) {
	m.Tables = slices.Clone(m.Tables)
	slices.SortFunc(m.Tables, func(a, b Table) int { return strings.Compare(a.ID, b.ID) })
	return artifact.Hash(m)
}

// Validate checks the table order, coverage and chunk identities against
// the approved plan. The reader separately compares the live source epoch.
func (m Manifest) Validate(p plan.Plan) error {
	return m.validate(p, false)
}

func (m Manifest) validate(p plan.Plan, initial bool) error {
	entries := p.Tables()
	needsSpool := slices.ContainsFunc(entries, func(o plan.Entry) bool { return o.Spool })
	if initial && m.Archive != nil || !initial && needsSpool && m.Archive == nil ||
		m.Archive != nil && (m.FormatVersion < packageVersion || !m.Archive.valid(needsSpool)) {
		return artifact.ErrInvalid
	}
	strategy := "integer_key_ranges"
	if slices.ContainsFunc(entries, func(o plan.Entry) bool { return o.Direct != nil || o.Spool }) {
		strategy = "per_table"
	}
	if !m.validViews(p) || !p.Executable || p.Chunking.Strategy != strategy || p.Chunking.TargetRows < 1 ||
		m.FormatVersion != versionFor(p) || m.Encoding == "" || m.Encoding != EncodingFor(p.Rules) || m.PlanHash != p.PlanHash ||
		m.Tables == nil || len(m.Tables) != len(entries) || len(m.Tables) == 0 && len(p.ViewOrder) == 0 && (m.FormatVersion < generatorVersion || len(m.Generators) == 0) {
		return artifact.ErrInvalid
	}
	for i, t := range m.Tables {
		if t.ID != entries[i].StableID || t.Rows < 0 || !t.checked(entries[i]) {
			return artifact.ErrInvalid
		}
		o := entries[i]
		if (t.Sizes != nil) != (m.FormatVersion >= budgetVersion) || t.Sizes != nil && !t.Sizes.valid(t.Rows, len(o.Columns), p.Chunking.MaxBytes) {
			return artifact.ErrInvalid
		}
		if o.Spool {
			digest, err := hex.DecodeString(t.SpoolDigest)
			if err != nil || len(digest) != 32 || m.FormatVersion < packageVersion || t.Whole != nil || o.Direct != nil ||
				!spoolKey(p, o) || p.Policy.NoStableKey != "table_spool" || initial && t.Chunks != nil {
				return artifact.ErrInvalid
			}
			if initial {
				continue
			}
		} else if t.SpoolDigest != "" {
			return artifact.ErrInvalid
		}
		if o.Direct != nil {
			if m.FormatVersion < directVersion || p.Policy.NoStableKey != "table_generation" ||
				len(o.PrimaryKey) != 0 || t.Chunks != nil || t.Whole == nil || t.Whole.Strategy != "table_generation" ||
				o.Direct.Strategy != t.Whole.Strategy || o.Direct.OnInterruption != "restart_whole_table" || o.Direct.Publication != "full_verify_then_rename" {
				return artifact.ErrInvalid
			}
			if b, err := hex.DecodeString(t.Whole.Digest); err != nil || len(b) != 32 {
				return artifact.ErrInvalid
			}
			continue
		}
		if t.Whole != nil || len(t.Chunks) == 0 {
			return artifact.ErrInvalid
		}
		remaining := t.Rows
		for n, c := range t.Chunks {
			id, err := chunkID(t.ID, n, c)
			digest, de := hex.DecodeString(c.Digest)
			last := n == len(t.Chunks)-1
			if err != nil || id != c.ID || de != nil || len(digest) != 32 || c.Rows < 0 || c.Rows > remaining ||
				c.Rows > int64(p.Chunking.TargetRows) || (!last && c.Rows != int64(p.Chunking.TargetRows)) ||
				(c.Rows == 0 && len(t.Chunks) != 1) || o.Spool && (c.After != nil || c.Through != nil) ||
				!o.Spool && ((c.After == nil) != (n == 0) || (c.Through == nil) != last) {
				return artifact.ErrInvalid
			}
			if !o.Spool && n > 0 && (*t.Chunks[n-1].Through != *c.After || (c.Through != nil && *c.After >= *c.Through)) {
				return artifact.ErrInvalid
			}
			remaining -= c.Rows
		}
		if remaining != 0 {
			return artifact.ErrInvalid
		}
	}
	return m.validateGenerators(p)
}

// Header is authenticated as associated data. Nonces are generated and
// prepended by the standard library. They do not change the approval hash.
type Header struct {
	FormatVersion   int       `json:"format_version"`
	Status          string    `json:"status"`
	ReadyForCutover bool      `json:"ready_for_cutover"`
	CreatedAt       time.Time `json:"created_at"`
	PlanHash        string    `json:"plan_hash"`
	CaptureHash     string    `json:"capture_hash"`
	PackageHash     string    `json:"package_hash,omitempty"`
	Level           string    `json:"evidence_level"`
	SourceIdentity  string    `json:"source_identity"`
	EvidenceHash    string    `json:"evidence_hash"`
}

type envelope struct {
	Header
	Data []byte `json:"aes_256_gcm"`
}

func Key(name string) (cipher.AEAD, error) {
	return artifact.Encryption(name, "", "")
}

func (m Manifest) Header(p plan.Plan) (Header, error) {
	if err := m.Validate(p); err != nil {
		return Header{}, err
	}
	sum, err := m.Hash()
	if err != nil {
		return Header{}, err
	}
	created := m.sealedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	if f := m.Epoch.Evidence; f.FormatVersion == 2 || m.Epoch.Audit != nil || p.Policy.Consistency == "immutable_source" {
		sum, err := checkEvidence(f, p, created)
		if err != nil || sum != m.Epoch.EvidenceHash || !m.Epoch.Audit.covers(f, created) {
			return Header{}, ErrFreeze
		}
	}
	h := Header{FormatVersion: m.FormatVersion, Status: "captured", CreatedAt: created, PlanHash: p.PlanHash,
		CaptureHash: sum, PackageHash: m.PackageHash(), Level: m.Epoch.Evidence.Level, SourceIdentity: m.Epoch.SourceIdentity, EvidenceHash: m.Epoch.EvidenceHash}
	return h, nil
}

func (m Manifest) Publish(path string, p plan.Plan, key cipher.AEAD) (Header, error) {
	h, err := m.Header(p)
	if err != nil {
		return Header{}, err
	}
	aad, err := json.Marshal(h)
	if err != nil {
		return Header{}, err
	}
	plain, err := json.Marshal(m)
	if err != nil || len(plain) > maxFile*3/4 {
		return Header{}, ErrLimit
	}
	data, err := json.Marshal(envelope{h, key.Seal(nil, nil, plain, aad)})
	if err != nil || len(data) >= maxFile {
		return Header{}, ErrLimit
	}
	// A symlink alias of a package must not let --out add an extra file
	// after preflight. Check the same directory we will write into.
	parent, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return Header{}, err
	}
	defer parent.Close()
	if _, err := parent.Lstat(spool.Manifest); !errors.Is(err, os.ErrNotExist) {
		return Header{}, artifact.ErrInvalid
	}
	if err := artifact.WriteNewAt(parent, filepath.Base(path), append(data, '\n')); err != nil {
		return Header{}, err
	}
	return h, nil
}

func Read(path string, p plan.Plan, expected string, key cipher.AEAD) (Manifest, error) {
	e, err := readEnvelope(path, p)
	if err != nil || expected == "" || expected != e.CaptureHash {
		return Manifest{}, artifact.ErrInvalid
	}
	return e.open(p, key)
}

// Review authenticates a previous capture for display at an approval
// stop. Only Read accepts an external approval and returns usable data.
func Review(path string, p plan.Plan, key cipher.AEAD) (Header, error) {
	e, err := readEnvelope(path, p)
	if err != nil {
		return Header{}, err
	}
	if _, err := e.open(p, key); err != nil {
		return Header{}, err
	}
	return e.Header, nil
}

func readEnvelope(path string, p plan.Plan) (envelope, error) {
	var e envelope
	data, err := artifact.ReadFile(path, maxFile)
	if err != nil || artifact.Decode(data, &e) != nil || e.FormatVersion != versionFor(p) || e.Status != "captured" ||
		e.ReadyForCutover || e.PlanHash != p.PlanHash || e.CaptureHash == "" {
		return envelope{}, artifact.ErrInvalid
	}
	return e, nil
}

func (e envelope) open(p plan.Plan, key cipher.AEAD) (Manifest, error) {
	aad, err := json.Marshal(e.Header)
	if err != nil {
		return Manifest{}, artifact.ErrInvalid
	}
	plain, err := key.Open(nil, nil, e.Data, aad)
	var m Manifest
	if err != nil || artifact.Decode(plain, &m) != nil || m.Epoch.Evidence.Level != e.Level ||
		m.Epoch.SourceIdentity != e.SourceIdentity || m.Epoch.EvidenceHash != e.EvidenceHash || m.PackageHash() != e.PackageHash {
		return Manifest{}, artifact.ErrInvalid
	}
	slices.SortFunc(m.Tables, func(a, b Table) int { return strings.Compare(a.ID, b.ID) })
	if sum, err := m.Hash(); err != nil || sum != e.CaptureHash || m.Validate(p) != nil {
		return Manifest{}, artifact.ErrInvalid
	}
	return m, nil
}

// A composite integer key remains a real constraint but cannot be used
// as a one-dimensional range cursor. PG v3 seals its whole table instead.
func spoolKey(p plan.Plan, o plan.Entry) bool {
	return len(o.PrimaryKey) == 0 || (plan.KingbaseStructure(p.Rules) || plan.IsOceanBase(p.Rules)) && len(o.PrimaryKey) > 1 && o.Spool
}
