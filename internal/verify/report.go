package verify

import (
	"errors"
	"reflect"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/value"
)

const FormatVersion = 9
const PrereqVersion = 10
const viewVersion = 8
const valueVersion = 7
const fingerprintVersion = 6
const generatorVersion = 5

type Evidence = multiset.Evidence

var ErrBudget = multiset.ErrBudget

// Loss reports only the changed non-NULL values observed at capture.
// Full verification independently recounts them before it can pass.
type Loss struct {
	TableID      string `json:"table_id"`
	Column       int    `json:"column_ordinal"`
	Rule         string `json:"rule"`
	Affected     int64  `json:"affected_rows"`
	LossType     string `json:"loss_type"`
	ApprovalHash string `json:"approval_hash"`
}

var ErrMismatch = errors.New("verification found differences")

// TargetShape describes the observed catalog. The receipt checks establish
// transfer completion only. They never supply the content evidence.
type TargetShape struct {
	PhysicalID  int64    `json:"physical_identity"`
	Fingerprint string   `json:"structure_fingerprint"`
	Matches     bool     `json:"matches_mapping"`
	Constraints bool     `json:"constraints_validated"`
	Receipts    bool     `json:"transfer_complete"`
	Members     []Member `json:"members,omitempty"`
}

type Member struct {
	ObjectID  string `json:"object_id"`
	Column    int    `json:"column_ordinal,omitempty"`
	Kind      string `json:"kind"`
	Expected  string `json:"expected_fingerprint"`
	Observed  string `json:"observed_fingerprint,omitempty"`
	Validated bool   `json:"validated"`
}

type Inventory struct {
	Prerequisites map[string]int64 // stable ID to verified physical function ID
	Views         []ViewShape
	ExactScope    bool
	Tables        []TargetShape
	Generators    []Generator
}

// No live sequence numbers or column maxima leave the encrypted capture.
// The verifier reads the catalog and never consumes a trial number.
type Generator struct {
	ObjectID            string `json:"object_id"`
	Kind                string `json:"kind"`
	TableID             string `json:"table_id,omitempty"`
	Column              int    `json:"column_ordinal,omitempty"`
	SourceCalled        bool   `json:"source_called"`
	Usage               string `json:"sequence_usage,omitempty"`
	PhysicalID          int64  `json:"physical_identity"`
	StepConfirmed       bool   `json:"step_confirmed"`
	StructureMatches    bool   `json:"structure_matches"`
	ContinuationMatches bool   `json:"continuation_matches"`
	HighWaterMatches    bool   `json:"bound_values_verified"`
	TrialValues         int    `json:"trial_values_consumed"`
}

func (g Generator) validated() bool {
	return g.PhysicalID > 0 && g.StepConfirmed && g.StructureMatches && g.ContinuationMatches && g.HighWaterMatches && g.TrialValues == 0
}

type Difference struct {
	ID          *int            `json:"bucket_id,omitempty"`
	Fingerprint string          `json:"bucket_fingerprint,omitempty"`
	SourceRows  int64           `json:"source_rows"`
	TargetRows  int64           `json:"target_rows"`
	Rows        []RowDifference `json:"rows,omitempty"`
}

type Table struct {
	ID                string       `json:"table_id"`
	Generation        int          `json:"generation"`
	SchemaHash        string       `json:"schema_contract_hash"`
	SourceFingerprint string       `json:"source_structure_fingerprint"`
	TypeApprovalHash  string       `json:"type_approval_hash,omitempty"`
	BehaviorChanged   bool         `json:"behavior_changed,omitempty"`
	TargetShape       TargetShape  `json:"target_structure"`
	CaptureMatched    bool         `json:"source_matches_capture"`
	Source            *Evidence    `json:"source,omitempty"`
	Target            *Evidence    `json:"target,omitempty"`
	Sample            *Sample      `json:"sample,omitempty"`
	Differences       []Difference `json:"difference_buckets"`
	Diagnosis         string       `json:"diagnosis,omitempty"`
	Truncated         bool         `json:"diagnosis_truncated,omitempty"`
	Problems          []string     `json:"problems"`
}

type Coverage struct {
	Approved         int  `json:"approved"`
	Scanned          int  `json:"scanned"`
	Matched          int  `json:"matched"`
	ExactTargetScope bool `json:"exact_target_scope"`
}

type ViewStatus struct {
	Objects         []ViewResult `json:"objects,omitempty"`
	Compiled        string       `json:"compiled"`
	ResultValidated string       `json:"result_validated"`
}

// Embedded by pointer so old reports retain their exact wire shape. Only
// successful full verification can mark the approved scope complete.
type ScopeReport struct {
	ScopeComplete         bool             `json:"scope_complete"`
	Scope                 plan.Coverage    `json:"scope"`
	Exclusions            []plan.Exclusion `json:"exclusions"`
	EnvironmentUnverified []string         `json:"environment_unverified"`
}

type Report struct {
	FormatVersion   int       `json:"format_version"`
	Status          string    `json:"status"`
	Conclusion      string    `json:"conclusion,omitzero"`
	ReadyForCutover bool      `json:"ready_for_cutover"`
	CreatedAt       time.Time `json:"created_at"`
	RunID           string    `json:"run_id"`
	AttemptID       string    `json:"attempt_id"`
	IdentityHash    string    `json:"identity_hash"`
	PlanHash        string    `json:"plan_hash"`
	CaptureHash     string    `json:"capture_hash"`
	PackageHash     string    `json:"package_hash"`
	Fingerprints    string    `json:"fingerprint_scheme,omitempty"`
	SourceIdentity  string    `json:"source_identity"`
	TargetIdentity  string    `json:"target_identity"`
	EpochHash       string    `json:"epoch_hash"`
	EvidenceLevel   string    `json:"source_evidence_level"`
	SourceProof     string    `json:"source_proof"`
	Level           string    `json:"level"`
	Mode            string    `json:"content_mode"`
	Encoding        string    `json:"encoding_version"`
	Mapping         string    `json:"mapping_version"`
	BucketBits      int       `json:"bucket_bits"`
	PeakBytes       int64     `json:"peak_temp_bytes"`
	Coverage        Coverage  `json:"object_coverage"`
	*ScopeReport
	StructureChanges []plan.StructureChange `json:"structure_changes,omitzero"`
	Tables           []Table                `json:"tables"`
	Constraints      string                 `json:"constraint_status"`
	Sequences        string                 `json:"sequence_status"`
	Identities       string                 `json:"identity_status"`
	Generators       []Generator            `json:"generator_states,omitzero"`
	Views            ViewStatus             `json:"views"`
	ApprovedLosses   []string               `json:"approved_losses"`
	LossReport       []Loss                 `json:"loss_report,omitzero"`
	Excluded         []string               `json:"excluded_objects"`
	Unverified       []string               `json:"unverified"`
	Pending          []string               `json:"application_cutover_pending"`
	Prerequisites    *deploy.Checklist      `json:"prerequisites,omitempty"`
	Programmability  *deploy.Checklist      `json:"programmability,omitempty"`
}

// A v1 report predates both fields. Omit only their zero values so strict
// artifact decoding preserves v1 while a v2 no-loss report still writes [].
func (r Report) compatibleWith(p plan.Plan) bool {
	if (r.FormatVersion == PrereqVersion) != (p.Prerequisites != nil) || !reflect.DeepEqual(r.Prerequisites, prerequisiteChecklist(p, r.ReadyForCutover)) {
		return false
	}
	if r.FormatVersion < FormatVersion && r.Programmability != nil || r.FormatVersion < viewVersion && len(r.Views.Objects) > 0 || r.FormatVersion < 4 && r.StructureChanges != nil || r.FormatVersion < generatorVersion && r.Generators != nil || r.FormatVersion < fingerprintVersion && r.Fingerprints != "" {
		return false
	}
	switch r.FormatVersion {
	case 1:
		return p.FormatVersion < plan.TransformVersion && p.Rules != plan.TransformRules && r.Conclusion == "" && r.LossReport == nil && r.ScopeReport == nil
	case 2:
		return p.FormatVersion < plan.ScopeVersion && r.Conclusion != "" && r.LossReport != nil && r.ScopeReport == nil
	case 3:
		return p.FormatVersion < plan.StructureVersion && r.Conclusion != "" && r.LossReport != nil && r.ScopeReport != nil
	case 4:
		return p.FormatVersion < plan.GeneratorVersion && r.Conclusion != "" && r.LossReport != nil && r.ScopeReport != nil && r.StructureChanges != nil
	case generatorVersion, fingerprintVersion, valueVersion, viewVersion, FormatVersion, PrereqVersion:
		if r.FormatVersion < viewVersion && p.FormatVersion >= plan.ViewVersion {
			return false
		}
		if r.FormatVersion == generatorVersion && p.FormatVersion >= plan.PackageVersion || r.FormatVersion >= fingerprintVersion && r.Fingerprints != fingerprintScheme {
			return false
		}
		return r.Conclusion != "" && r.LossReport != nil && r.ScopeReport != nil && r.StructureChanges != nil && r.Generators != nil
	default:
		return false
	}
}

func newReport(r load.Run, p plan.Plan, m capture.Manifest) Report {
	entries := p.Tables()
	encoding := p.CanonicalVersion()
	if p.Rules == plan.LegacyRules {
		encoding = value.LegacyVersion
	}
	report := Report{FormatVersion: FormatVersion, Status: "VERIFYING", Conclusion: "incomplete", CreatedAt: time.Now().UTC(),
		RunID: r.RunID, AttemptID: r.AttemptID, IdentityHash: r.IdentityHash, PlanHash: r.PlanHash, CaptureHash: r.CaptureHash, PackageHash: m.PackageHash(),
		SourceIdentity: r.SourceIdentity, TargetIdentity: r.TargetIdentity, EpochHash: r.EpochHash, EvidenceLevel: m.Epoch.Evidence.Level,
		Level: p.Verification.Level, Mode: p.Verification.ContentMode, SourceProof: p.Verification.SourceProof,
		Encoding: encoding, Mapping: p.Rules, BucketBits: p.Verification.BucketBits, Coverage: Coverage{Approved: len(entries)},
		ScopeReport: &ScopeReport{Scope: p.ScopeCoverage(), Exclusions: []plan.Exclusion{}, EnvironmentUnverified: []string{"legacy_database_scope", "legacy_environment"}},
		Tables:      []Table{}, StructureChanges: []plan.StructureChange{}, Generators: []Generator{}, Constraints: "unverified", Sequences: "not_applicable", Identities: "not_applicable",
		Views: ViewStatus{Compiled: "not_applicable", ResultValidated: "not_applicable"}, ApprovedLosses: []string{}, LossReport: []Loss{}, Excluded: []string{},
		Unverified: []string{"full_verification_pending"},
		Pending:    []string{"permissions", "functions_and_triggers", "application_sql_and_transactions", "manual_cutover_decision"}}
	if p.Prerequisites != nil {
		report.FormatVersion = PrereqVersion
		report.Prerequisites = prerequisiteChecklist(p, false)
	}
	if len(p.ViewOrder) > 0 {
		report.Views.Compiled = "unverified"
		report.Views.ResultValidated = "unverified"
		if p.Verification.Views == "compiled" {
			report.Views.ResultValidated = "not_requested"
			report.Pending = append(report.Pending, "view_results_not_validated")
		}
	}
	if m.Offline() {
		report.SourceProof = "sealed_independent_scan"
		report.Pending = append(report.Pending, "source_changes_since_package_seal")
	}
	if m.Epoch.Evidence.Level == "frozen_writes" && m.Epoch.Audit == nil {
		report.Pending = append(report.Pending, "source_unchanged_not_guaranteed_without_independent_audit")
	}
	if p.Scope != nil {
		report.EnvironmentUnverified = p.Scope.Unverified
	}
	for _, o := range p.Generators() {
		if o.Kind == "sequence" {
			report.Sequences = "unverified"
		} else {
			report.Identities = "unverified"
		}
	}
	for _, o := range p.Objects {
		report.StructureChanges = append(report.StructureChanges, o.Changes...)
		if o.Decision == plan.Excluded {
			report.Excluded = append(report.Excluded, o.StableID)
			report.Exclusions = append(report.Exclusions, *o.Exclusion)
		}
	}
	for i, o := range entries {
		for j, col := range o.Mappings {
			if tr := col.Transform; tr != nil {
				report.ApprovedLosses = append(report.ApprovedLosses, tr.ApprovalHash)
				report.LossReport = append(report.LossReport, Loss{TableID: o.StableID, Column: col.Column,
					Rule: tr.Rule, Affected: m.Tables[i].Preflight[j].Affected, LossType: tr.LossType, ApprovalHash: tr.ApprovalHash})
			}
		}
	}
	return report
}

func validate(r load.Run, p plan.Plan, m capture.Manifest) error {
	switch r.Status {
	case "DATA_LOADED", "VERIFYING", "READY_FOR_CUTOVER", "SAMPLED", "BLOCKED":
	default:
		return artifact.ErrInvalid
	}
	if (p.Verification.Level != "full" && p.Verification.Level != "sampled") ||
		r.Status == "READY_FOR_CUTOVER" && p.Verification.Level != "full" || r.Status == "SAMPLED" && p.Verification.Level != "sampled" ||
		p.Verification.SourceProof != "independent_scan" ||
		p.Verification.ContentMode != "sorted_row_digest_multiset" || p.Verification.BucketBits < 1 || p.Verification.BucketBits > 16 ||
		r.ValidateInputs(p, m) != nil || len(r.UnknownChunks) != 0 {
		return artifact.ErrInvalid
	}
	var count int64
	var chunks, direct int
	for _, t := range m.Tables {
		if t.Whole != nil {
			direct++
		}
		count += t.Rows
		chunks += len(t.Chunks)
	}
	// The precise batch count for a heap is recorded only at normal EOF.
	// Inventory checks it against the sealed table receipt and current generation.
	if r.LoadedRows != count || r.CompletedChunks < chunks+direct || direct == 0 && r.CompletedChunks != chunks {
		return artifact.ErrInvalid
	}
	return nil
}

func (t *Table) compare(a, b multiset.Summary) {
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
	for id, x := range a.Buckets {
		if y := b.Buckets[id]; x != y {
			t.Differences = append(t.Differences, Difference{ID: &id, SourceRows: x.Count, TargetRows: y.Count})
		}
	}
	if a.Digest != b.Digest || len(t.Differences) > 0 {
		t.Problems = append(t.Problems, "content_mismatch")
	}
}
