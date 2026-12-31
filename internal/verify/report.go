package verify

import (
	"errors"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/value"
)

const FormatVersion = 1

var ErrMismatch = errors.New("full verification found differences")

// TargetShape describes the observed catalog. The receipt checks establish
// transfer completion only. They never supply the content evidence.
type TargetShape struct {
	PhysicalID  int64  `json:"physical_identity"`
	Fingerprint string `json:"structure_fingerprint"`
	Matches     bool   `json:"matches_mapping"`
	Constraints bool   `json:"constraints_validated"`
	Receipts    bool   `json:"transfer_complete"`
}

type Inventory struct {
	ExactScope bool
	Tables     []TargetShape
}

type Difference struct {
	ID         int   `json:"bucket_id"`
	SourceRows int64 `json:"source_rows"`
	TargetRows int64 `json:"target_rows"`
}

type Table struct {
	ID                string       `json:"table_id"`
	Generation        int          `json:"generation"`
	SchemaHash        string       `json:"schema_contract_hash"`
	SourceFingerprint string       `json:"source_structure_fingerprint"`
	TargetShape       TargetShape  `json:"target_structure"`
	CaptureMatched    bool         `json:"source_matches_capture"`
	Source            *Evidence    `json:"source,omitempty"`
	Target            *Evidence    `json:"target,omitempty"`
	Differences       []Difference `json:"difference_buckets"`
	Problems          []string     `json:"problems"`
}

type Coverage struct {
	Approved         int  `json:"approved"`
	Scanned          int  `json:"scanned"`
	Matched          int  `json:"matched"`
	ExactTargetScope bool `json:"exact_target_scope"`
}

type ViewStatus struct {
	Compiled        string `json:"compiled"`
	ResultValidated string `json:"result_validated"`
}

type Report struct {
	FormatVersion   int        `json:"format_version"`
	Status          string     `json:"status"`
	ReadyForCutover bool       `json:"ready_for_cutover"`
	CreatedAt       time.Time  `json:"created_at"`
	RunID           string     `json:"run_id"`
	AttemptID       string     `json:"attempt_id"`
	IdentityHash    string     `json:"identity_hash"`
	PlanHash        string     `json:"plan_hash"`
	CaptureHash     string     `json:"capture_hash"`
	PackageHash     string     `json:"package_hash"`
	SourceIdentity  string     `json:"source_identity"`
	TargetIdentity  string     `json:"target_identity"`
	EpochHash       string     `json:"epoch_hash"`
	EvidenceLevel   string     `json:"source_evidence_level"`
	SourceProof     string     `json:"source_proof"`
	Level           string     `json:"level"`
	Mode            string     `json:"content_mode"`
	Encoding        string     `json:"encoding_version"`
	Mapping         string     `json:"mapping_version"`
	BucketBits      int        `json:"bucket_bits"`
	PeakBytes       int64      `json:"peak_temp_bytes"`
	Coverage        Coverage   `json:"object_coverage"`
	Tables          []Table    `json:"tables"`
	Constraints     string     `json:"constraint_status"`
	Sequences       string     `json:"sequence_status"`
	Identities      string     `json:"identity_status"`
	Views           ViewStatus `json:"views"`
	ApprovedLosses  []string   `json:"approved_losses"`
	Excluded        []string   `json:"excluded_objects"`
	Unverified      []string   `json:"unverified"`
	Pending         []string   `json:"application_cutover_pending"`
}

func newReport(r load.Run, p plan.Plan, m capture.Manifest) Report {
	return Report{FormatVersion: FormatVersion, Status: "VERIFYING", CreatedAt: time.Now().UTC(),
		RunID: r.RunID, AttemptID: r.AttemptID, IdentityHash: r.IdentityHash, PlanHash: r.PlanHash, CaptureHash: r.CaptureHash,
		SourceIdentity: r.SourceIdentity, TargetIdentity: r.TargetIdentity, EpochHash: r.EpochHash, EvidenceLevel: m.Epoch.Evidence.Level,
		Level: p.Verification.Level, Mode: p.Verification.ContentMode, SourceProof: p.Verification.SourceProof,
		Encoding: value.Version, Mapping: p.Rules, BucketBits: p.Verification.BucketBits, Coverage: Coverage{Approved: len(p.Objects)},
		Tables: []Table{}, Constraints: "unverified", Sequences: "not_applicable", Identities: "not_applicable",
		Views: ViewStatus{"not_applicable", "not_applicable"}, ApprovedLosses: []string{}, Excluded: []string{},
		Unverified: []string{"full_verification_pending"},
		Pending:    []string{"permissions", "functions_and_triggers", "application_sql_and_transactions", "manual_cutover_decision"}}
}

func validate(r load.Run, p plan.Plan, m capture.Manifest) error {
	switch r.Status {
	case "DATA_LOADED", "VERIFYING", "READY_FOR_CUTOVER", "BLOCKED":
	default:
		return artifact.ErrInvalid
	}
	if p.Verification.Level != "full" || p.Verification.SourceProof != "independent_scan" ||
		p.Verification.ContentMode != "sorted_row_digest_multiset" || p.Verification.BucketBits < 1 || p.Verification.BucketBits > 16 ||
		p.Policy.Consistency != "frozen_writes" || m.Validate(p) != nil || len(r.Tables) != len(p.Objects) ||
		r.PlanHash != p.PlanHash || r.ProfileID != p.Target.ProfileID || r.Namespace != p.Target.Namespace ||
		r.Rules != p.Rules || r.Encoding != m.Encoding || r.SourceIdentity != m.Epoch.SourceIdentity || r.Strategy != "prepared_row" {
		return artifact.ErrInvalid
	}
	epoch, err := artifact.Hash(m.Epoch)
	if err != nil || epoch != r.EpochHash {
		return artifact.ErrInvalid
	}
	sum, err := m.Hash()
	if err != nil || sum != r.CaptureHash {
		return artifact.ErrInvalid
	}
	var count int64
	var chunks int
	for i, t := range m.Tables {
		g := r.Tables[i]
		if g.TableID != t.ID || g.PhysicalID <= 0 || g.Number != 1 {
			return artifact.ErrInvalid
		}
		count += t.Rows
		chunks += len(t.Chunks)
	}
	if r.LoadedRows != count || r.CompletedChunks != chunks {
		return artifact.ErrInvalid
	}
	return nil
}

func (t *Table) compare(a, b summary) {
	left, right := a.Evidence, b.Evidence
	t.Source, t.Target = &left, &right
	if !t.CaptureMatched {
		t.Problems = append(t.Problems, "source_changed_since_capture")
	}
	if a.ExactCount != a.Scanned || b.ExactCount != b.Scanned {
		t.Problems = append(t.Problems, "scan_count_mismatch")
	}
	if a.ExactCount != b.ExactCount {
		t.Problems = append(t.Problems, "row_count_mismatch")
	}
	for id, x := range a.buckets {
		if y := b.buckets[id]; x != y {
			t.Differences = append(t.Differences, Difference{id, x.count, y.count})
		}
	}
	if a.Digest != b.Digest || len(t.Differences) > 0 {
		t.Problems = append(t.Problems, "content_mismatch")
	}
}
