// Package samples manages fixture policy, deterministic synthetic fixtures
// and encrypted real sample rows for dbark prog workspaces.
//
// By default a workspace contains only synthetic fixtures. Real sample rows
// require separate interactive human approval, mark the workspace sensitive,
// and are stored only in an authenticated-encrypted file using the project's
// artifact encryption primitives. Business values never appear in approval
// records, summaries, logs or errors.
package samples

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
)

// FormatVersion covers both Approval and the encrypted Bundle payload.
const FormatVersion = 1

const (
	// File is the workspace-relative path of the encrypted real sample rows.
	File = "samples/rows.enc"
	// Purpose separates prog sample encryption keys from package and verify keys.
	Purpose = "prog_samples"

	// ModeSynthetic is the default policy: no real business rows enter the workspace.
	ModeSynthetic = "synthetic_only"
	// ModeRealApproved means an operator interactively approved bounded real sample rows.
	ModeRealApproved = "real_samples_approved"

	// DefaultNotice explains the default fixture policy in context.json.
	DefaultNotice = "synthetic fixtures only by default; real source rows require separate interactive approval and sensitive workspace encryption"
	// SensitiveNotice explains the active protection when real sample rows are present.
	SensitiveNotice = "workspace is marked sensitive: approved real sample rows are encrypted in samples/rows.enc with restricted permissions; never print or copy business values into logs or summaries"

	// DefaultLimit and MaxLimit bound how many rows per table may be sampled.
	DefaultLimit       = 5
	MaxLimit           = 100
	MaxCiphertextBytes = 16 << 20
	// MaxPlaintextBytes bounds cumulative sample data across all tables while
	// rows are collected, before JSON marshaling and AEAD sealing.
	MaxPlaintextBytes = MaxCiphertextBytes - 4096
)

var (
	// ErrLimit reports a sample row or value that exceeds configured bounds.
	ErrLimit = errors.New("sample rows exceed the configured size or row limit")
	// ErrNoRelations reports an object with no planned tables to sample.
	ErrNoRelations = errors.New("the object has no planned tables available for sampling")
)

// TableSummary records safe metadata about sampled tables without any row values.
type TableSummary struct {
	StableID string `json:"stable_id"`
	Name     string `json:"name"`
	RowCount int    `json:"row_count"`
}

// EncryptionMeta records the encryption parameters without ever storing key material.
type EncryptionMeta struct {
	Algorithm string `json:"algorithm"`
	KDF       string `json:"kdf"`
	KeyEnv    string `json:"key_env"`
	Purpose   string `json:"purpose"`
}

// Approval is the sealed, non-sensitive record of a human approval to include
// bounded encrypted real sample rows in one workspace.
type Approval struct {
	FormatVersion    int            `json:"format_version"`
	StableID         string         `json:"stable_id"`
	ObjectDigest     string         `json:"object_digest"`
	PlanHash         string         `json:"plan_hash"`
	Reason           string         `json:"reason"`
	ConfirmedBy      string         `json:"confirmed_by"`
	ApprovedAt       time.Time      `json:"approved_at"`
	LimitPerTable    int            `json:"limit_per_table"`
	Tables           []TableSummary `json:"tables"`
	Encryption       EncryptionMeta `json:"encryption"`
	CiphertextSHA256 string         `json:"ciphertext_sha256"`
	ApprovalHash     string         `json:"approval_hash"`
}

func (a Approval) sum() (string, error) {
	a.ApprovalHash = ""
	return artifact.Hash(a)
}

// Verify checks the shape and canonical hash of an Approval record.
func (a Approval) Verify() error {
	if a.FormatVersion != FormatVersion || a.StableID == "" || a.ObjectDigest == "" || a.PlanHash == "" ||
		!validReason(a.Reason) || a.ConfirmedBy != "interactive_tty" || a.ApprovedAt.IsZero() ||
		a.LimitPerTable < 1 || a.LimitPerTable > MaxLimit || len(a.Tables) == 0 ||
		a.Encryption.Algorithm != "AES-256-GCM" || a.Encryption.KDF != "HKDF-SHA256" ||
		a.Encryption.KeyEnv == "" || a.Encryption.Purpose != Purpose || len(a.CiphertextSHA256) != 64 {
		return artifact.ErrInvalid
	}
	for i, t := range a.Tables {
		if t.StableID == "" || t.Name == "" || t.RowCount < 0 || t.RowCount > a.LimitPerTable {
			return artifact.ErrInvalid
		}
		if i > 0 && a.Tables[i-1].StableID >= t.StableID {
			return artifact.ErrInvalid
		}
	}
	got, err := a.sum()
	if err != nil || got != a.ApprovalHash {
		return artifact.ErrInvalid
	}
	return nil
}

func validReason(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 1000 && !strings.ContainsFunc(s, unicode.IsControl)
}

// Cell stores one typed value inside an encrypted Bundle or a synthetic fixture.
type Cell struct {
	Null  bool   `json:"null,omitempty"`
	Kind  string `json:"kind,omitempty"` // int, float, bool, text, decimal, time, binary_base64
	Value string `json:"value,omitempty"`
}

// TableData holds rows for one table. For real samples, this type exists only
// in memory and inside the AES-256-GCM encrypted samples/rows.enc artifact.
type TableData struct {
	StableID string   `json:"stable_id"`
	Name     string   `json:"name"`
	Columns  []string `json:"columns"`
	Rows     [][]Cell `json:"rows"`
}

// Bundle is the plaintext payload encrypted inside samples/rows.enc.
type Bundle struct {
	FormatVersion int         `json:"format_version"`
	RunID         string      `json:"run_id"`
	StableID      string      `json:"stable_id"`
	ObjectDigest  string      `json:"object_digest"`
	PlanHash      string      `json:"plan_hash"`
	Tables        []TableData `json:"tables"`
}

func aad(runID, stableID, objectDigest, planHash string) []byte {
	return []byte(runID + "\x00" + stableID + "\x00" + objectDigest + "\x00" + planHash)
}

// Seal encrypts a sample Bundle with AES-256-GCM using a key derived from
// keyEnv via HKDF-SHA256, and returns the ciphertext and sealed Approval.
func Seal(keyEnv string, bundle Bundle, reason string, limit int, at time.Time) ([]byte, Approval, error) {
	if bundle.RunID == "" || bundle.StableID == "" || bundle.ObjectDigest == "" || bundle.PlanHash == "" ||
		!validReason(reason) || limit < 1 || limit > MaxLimit || len(bundle.Tables) == 0 {
		return nil, Approval{}, artifact.ErrInvalid
	}
	bundle.FormatVersion = FormatVersion
	bundle.Tables = slices.Clone(bundle.Tables)
	slices.SortFunc(bundle.Tables, func(a, b TableData) int { return strings.Compare(a.StableID, b.StableID) })
	summaries := make([]TableSummary, len(bundle.Tables))
	for i := range bundle.Tables {
		t := &bundle.Tables[i]
		if t.StableID == "" || t.Name == "" || len(t.Columns) == 0 || len(t.Rows) > limit {
			return nil, Approval{}, artifact.ErrInvalid
		}
		if i > 0 && bundle.Tables[i-1].StableID == t.StableID {
			return nil, Approval{}, artifact.ErrInvalid
		}
		if t.Rows == nil {
			t.Rows = [][]Cell{}
		}
		for _, row := range t.Rows {
			if len(row) != len(t.Columns) {
				return nil, Approval{}, artifact.ErrInvalid
			}
		}
		summaries[i] = TableSummary{StableID: t.StableID, Name: t.Name, RowCount: len(t.Rows)}
	}
	aead, err := artifact.Encryption(keyEnv, Purpose, bundle.RunID)
	if err != nil {
		return nil, Approval{}, err
	}
	plain, err := json.Marshal(bundle)
	defer clear(plain)
	if err != nil {
		return nil, Approval{}, artifact.ErrInvalid
	}
	if len(plain) > MaxCiphertextBytes-aead.Overhead() {
		return nil, Approval{}, ErrLimit
	}
	ciphertext := aead.Seal(nil, nil, plain, aad(bundle.RunID, bundle.StableID, bundle.ObjectDigest, bundle.PlanHash))
	ap := Approval{
		FormatVersion: FormatVersion,
		StableID:      bundle.StableID,
		ObjectDigest:  bundle.ObjectDigest,
		PlanHash:      bundle.PlanHash,
		Reason:        reason,
		ConfirmedBy:   "interactive_tty",
		ApprovedAt:    at.UTC().Truncate(time.Second),
		LimitPerTable: limit,
		Tables:        summaries,
		Encryption: EncryptionMeta{
			Algorithm: "AES-256-GCM",
			KDF:       "HKDF-SHA256",
			KeyEnv:    keyEnv,
			Purpose:   Purpose,
		},
		CiphertextSHA256: artifact.SHA256(ciphertext),
	}
	if ap.ApprovalHash, err = ap.sum(); err != nil {
		return nil, Approval{}, err
	}
	if err := ap.Verify(); err != nil {
		return nil, Approval{}, err
	}
	return ciphertext, ap, nil
}

// Open authenticates and decrypts samples/rows.enc against its Approval and run.
func Open(keyEnv string, ap Approval, ciphertext []byte, runID string) (Bundle, error) {
	if runID == "" || ap.Verify() != nil || artifact.SHA256(ciphertext) != ap.CiphertextSHA256 {
		return Bundle{}, artifact.ErrInvalid
	}
	aead, err := artifact.Encryption(keyEnv, Purpose, runID)
	if err != nil {
		return Bundle{}, err
	}
	if len(ciphertext) > MaxCiphertextBytes {
		return Bundle{}, artifact.ErrInvalid
	}
	plain, err := aead.Open(nil, nil, ciphertext, aad(runID, ap.StableID, ap.ObjectDigest, ap.PlanHash))
	defer clear(plain)
	if err != nil {
		return Bundle{}, artifact.ErrInvalid
	}
	var b Bundle
	if artifact.Decode(plain, &b) != nil || b.FormatVersion != FormatVersion || b.RunID != runID ||
		b.StableID != ap.StableID || b.ObjectDigest != ap.ObjectDigest || b.PlanHash != ap.PlanHash ||
		len(b.Tables) != len(ap.Tables) {
		return Bundle{}, artifact.ErrInvalid
	}
	for i, t := range b.Tables {
		want := ap.Tables[i]
		if t.StableID != want.StableID || t.Name != want.Name || len(t.Rows) != want.RowCount {
			return Bundle{}, artifact.ErrInvalid
		}
	}
	return b, nil
}

// Synthetic generates deterministic, schema-derived synthetic fixture rows
// without connecting to any database or using business data.
func Synthetic(stableID, name string, cols []catalog.Column) TableData {
	colNames := make([]string, len(cols))
	row1 := make([]Cell, len(cols))
	row2 := make([]Cell, len(cols))
	for i, c := range cols {
		colNames[i] = c.Name
		row1[i] = syntheticCell(c, 1)
		if c.Nullable {
			row2[i] = Cell{Null: true}
		} else {
			row2[i] = syntheticCell(c, 2)
		}
	}
	return TableData{
		StableID: stableID,
		Name:     name,
		Columns:  colNames,
		Rows:     [][]Cell{row1, row2},
	}
}

// sizeBudget tracks a cumulative byte cap across tables and rows during
// streaming sample collection so oversized datasets stop before buffering.
type sizeBudget struct {
	left int64
}

func newSizeBudget(limit int64) *sizeBudget {
	return &sizeBudget{left: limit}
}

func (b *sizeBudget) take(n int64) error {
	if n < 0 || n > b.left {
		return ErrLimit
	}
	b.left -= n
	return nil
}

func tableHeaderEstimate(stableID, name string, cols []string) int64 {
	n := int64(len(stableID) + len(name) + 64)
	for _, c := range cols {
		n += quotedJSONLen(c) + 4
	}
	return n
}

func cellEncodedEstimate(c Cell) int64 {
	if c.Null {
		return 16
	}
	return int64(len(c.Kind)) + quotedJSONLen(c.Value) + 28
}

// quotedJSONLen returns an upper bound on the JSON-encoded length of s
// without allocating.
func quotedJSONLen(s string) int64 {
	n := int64(len(s)) + 2
	for i := 0; i < len(s); i++ {
		if b := s[i]; b < 0x20 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
			n += 5 // worst-case \u00XX expansion
		}
	}
	return n
}

func syntheticCell(c catalog.Column, seq int) Cell {
	t := strings.ToLower(c.Type)
	switch {
	case strings.Contains(t, "bit") || t == "boolean" || t == "bool":
		return Cell{Kind: "bool", Value: fmt.Sprint(seq%2 == 1)}
	case strings.Contains(t, "int"):
		return Cell{Kind: "int", Value: fmt.Sprint(seq)}
	case strings.Contains(t, "dec") || strings.Contains(t, "num") || strings.Contains(t, "money"):
		if c.Scale > 0 {
			return Cell{Kind: "decimal", Value: fmt.Sprintf("%d.%s", seq, strings.Repeat("0", min(c.Scale, 6)))}
		}
		return Cell{Kind: "decimal", Value: fmt.Sprint(seq)}
	case strings.Contains(t, "float") || strings.Contains(t, "real") || strings.Contains(t, "double"):
		return Cell{Kind: "float", Value: fmt.Sprintf("%d.5", seq)}
	case strings.Contains(t, "date") && !strings.Contains(t, "time"):
		return Cell{Kind: "time", Value: fmt.Sprintf("2020-01-%02d", seq)}
	case strings.Contains(t, "time"):
		return Cell{Kind: "time", Value: fmt.Sprintf("2020-01-%02dT00:00:00Z", seq)}
	case strings.Contains(t, "bin") || strings.Contains(t, "bytea"):
		return Cell{Kind: "binary_base64", Value: base64.StdEncoding.EncodeToString([]byte{byte(seq)})}
	default:
		s := fmt.Sprintf("synthetic_%d", seq)
		if c.MaxBytes > 0 && len(s) > c.MaxBytes {
			s = s[:c.MaxBytes]
		}
		return Cell{Kind: "text", Value: s}
	}
}
