// Package review binds a human decision to one exact translation and its verification mode.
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
	"github.com/whynpc9/dbark/internal/prog/disposition"
)

const (
	// Version 3 binds the verification mode, individual decisions and any
	// dependency changes caused by an observed fixture rebuild during replay.
	// Version 4 binds the trigger DML evidence and catalog v3.
	Version        = 4
	CatalogVersion = disposition.CatalogVersion
	Interactive    = "tty"
	Signed         = "ed25519"
)

// Binding is the semantic part of a review. Notes, provenance and display
// order never enter a decision. Target and test hashes cover the exact files.
type Binding struct {
	VerificationMode    string   `json:"verification_mode"`
	Warning             string   `json:"warning,omitempty"`
	ItemApprovals       []string `json:"item_approval_hashes"`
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

func (b Binding) Conditions() disposition.Conditions {
	return disposition.Conditions{Mode: b.VerificationMode, Catalog: b.CatalogVersion, Warning: b.Warning,
		Decisions: b.ItemApprovals, Differences: b.ApprovedDifferences}
}

func (b Binding) valid() bool {
	if b.FormatVersion != Version || b.RunID == "" || b.ContextVersion < 1 ||
		!b.Conditions().Valid() ||
		b.VerificationMode == disposition.Tested && (!Digest(b.TestSuiteHash) || !Digest(b.TestResultHash)) ||
		b.VerificationMode == disposition.CompiledOnly && (b.TestSuiteHash != "" || b.TestResultHash != "") {
		return false
	}
	for _, h := range []string{b.StableID, b.PlanHash, b.ObjectDigest, b.SourceDefHash, b.TargetSQLHash, b.DispositionHash, b.ContextHash, b.ProfileHash, b.EvidenceHash} {
		if !Digest(h) {
			return false
		}
	}
	return true
}

// Rebuild binds the original review when a procedure recreated its own
// fixture tables during approval replay. The main binding always addresses
// the new physical objects. No other input is allowed to vary.
type Rebuild struct {
	ReviewHash       string `json:"review_hash"`
	Dependencies     string `json:"dependencies"`
	TestDependencies string `json:"test_dependencies"`
}

type Decision struct {
	Rebuild *Rebuild `json:"rebuild,omitempty"`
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
	if x := d.Rebuild; x != nil && (d.VerificationMode != disposition.Tested ||
		!Digest(x.ReviewHash) || !Digest(x.Dependencies) || !Digest(x.TestDependencies)) {
		return nil, artifact.ErrInvalid
	}
	if !d.Binding.valid() || !Name(d.Approver) || d.At.IsZero() ||
		(d.Method != Interactive && d.Method != Signed) || len(d.PublicKey) != ed25519.PublicKeySize {
		return nil, artifact.ErrInvalid
	}
	return json.Marshal(struct {
		Domain string
		Decision
	}{"dbark/prog/approval/v4", d})
}

func Sign(b Binding, approver, method string, key ed25519.PrivateKey) (Record, error) {
	return SignReplay(b, nil, approver, method, key)
}

func SignReplay(b Binding, rebuilt *Rebuild, approver, method string, key ed25519.PrivateKey) (Record, error) {
	if len(key) != ed25519.PrivateKeySize {
		return Record{}, artifact.ErrInvalid
	}
	d := Decision{Binding: b, Rebuild: rebuilt, Approver: approver, At: time.Now().UTC(), Method: method, PublicKey: key.Public().(ed25519.PublicKey)}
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
