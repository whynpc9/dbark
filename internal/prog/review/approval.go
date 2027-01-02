// Package review binds a human decision to one tested translation.
// A workspace hash detects edits. Only an independently trusted signer
// can authorize a deployment.
package review

import (
	"crypto/ed25519"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/whynpc9/dbark/internal/artifact"
)

const (
	// Version 2 binds source side and read-only authorization in EvidenceHash.
	Version = 2
	// CatalogVersion 1 admits no behavioral differences.
	CatalogVersion = 1
	Interactive    = "tty"
	Signed         = "ed25519"
)

// Binding is the semantic part of a review. Notes, provenance and display
// order never enter a decision. Target and test hashes cover the exact files.
type Binding struct {
	FormatVersion       int      `json:"format_version"`
	RunID               string   `json:"prog_run_id"`
	StableID            string   `json:"stable_id"`
	PlanHash            string   `json:"plan_hash"`
	ObjectDigest        string   `json:"object_digest"`
	SourceDefHash       string   `json:"source_def_hash"`
	TargetSQLHash       string   `json:"target_sql_hash"`
	DispositionHash     string   `json:"disposition_hash"`
	TestSuiteHash       string   `json:"test_suite_hash"`
	TestResultHash      string   `json:"test_result_hash"`
	ContextVersion      int      `json:"context_version"`
	ContextHash         string   `json:"context_hash"`
	CatalogVersion      int      `json:"catalog_version"`
	ProfileHash         string   `json:"capability_profile_hash"`
	EvidenceHash        string   `json:"evidence_hash"` // outline, rules, registrations, dependencies and waivers
	ApprovedDifferences []string `json:"approved_differences"`
}

func (b Binding) Hash() (string, error) { return artifact.Hash(b) }

func Digest(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

func (b Binding) valid() bool {
	if b.FormatVersion != Version || b.RunID == "" || b.ContextVersion < 1 ||
		b.CatalogVersion != CatalogVersion || b.ApprovedDifferences == nil || len(b.ApprovedDifferences) != 0 {
		return false
	}
	for _, h := range []string{b.StableID, b.PlanHash, b.ObjectDigest, b.SourceDefHash, b.TargetSQLHash, b.DispositionHash, b.TestSuiteHash, b.TestResultHash, b.ContextHash, b.ProfileHash, b.EvidenceHash} {
		if !Digest(h) {
			return false
		}
	}
	return true
}

type Decision struct {
	Binding
	Approver  string    `json:"approver"`
	At        time.Time `json:"approved_at"`
	Method    string    `json:"method"`
	PublicKey []byte    `json:"public_key"`
}

type Record struct {
	Decision
	Signature []byte `json:"signature"`
}

func (r Record) SignerID() string { return artifact.SHA256(r.PublicKey) }

func Name(s string) bool {
	return s != "" && len(s) <= 128 && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsPrint(r)
	})
}

func (d Decision) message() ([]byte, error) {
	if !d.Binding.valid() || !Name(d.Approver) || d.At.IsZero() ||
		(d.Method != Interactive && d.Method != Signed) || len(d.PublicKey) != ed25519.PublicKeySize {
		return nil, artifact.ErrInvalid
	}
	return json.Marshal(struct {
		Domain string
		Decision
	}{"dbark/prog/approval/v2", d})
}

func Sign(b Binding, approver, method string, key ed25519.PrivateKey) (Record, error) {
	if len(key) != ed25519.PrivateKeySize {
		return Record{}, artifact.ErrInvalid
	}
	d := Decision{b, approver, time.Now().UTC(), method, key.Public().(ed25519.PublicKey)}
	message, err := d.message()
	if err != nil {
		return Record{}, err
	}
	return Record{d, ed25519.Sign(key, message)}, nil
}

// Check verifies the signature and exact binding. A signature by itself
// cannot tell the deployment operator which public key to trust.
func (r Record) Check(want Binding) error {
	message, err := r.message()
	got, e1 := r.Binding.Hash()
	expected, e2 := want.Hash()
	if err != nil || e1 != nil || e2 != nil || got != expected || !ed25519.Verify(r.PublicKey, message, r.Signature) {
		return artifact.ErrInvalid
	}
	return nil
}

// Trust comes from the operator, never from the checked directory. TTY
// decisions use a separate run-specific key derived from the migration key.
type Trust struct {
	KeyEnv  string
	Signers []string
}

func (t Trust) Verify(r Record, want Binding) error {
	if err := r.Check(want); err != nil {
		return err
	}
	if r.Method == Interactive {
		key, err := TerminalKey(t.KeyEnv, want.RunID)
		if err != nil {
			return err
		}
		defer clear(key)
		if key.Public().(ed25519.PublicKey).Equal(ed25519.PublicKey(r.PublicKey)) {
			return nil
		}
	} else if slices.Contains(t.Signers, r.SignerID()) {
		return nil
	}
	return artifact.ErrInvalid
}
