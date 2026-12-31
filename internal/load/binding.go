package load

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/plan"
)

const RecoveryVersion = 3

// A preparation binding authorizes only the initial DDL of this run. The
// immutable recovery binding seals physical IDs before the first claim.
// Neither contains progress or grants authority to skip a chunk.
type Binding struct {
	FormatVersion int `json:"format_version"`
	RunVersion    int `json:"run_version"`
	Identity
	IdentityHash string       `json:"identity_hash"`
	ControlHash  string       `json:"control_hash"`
	Tables       []Generation `json:"tables"`
	Retired      []Generation `json:"retired_generations,omitempty"`
	Preparing    bool         `json:"preparing,omitempty"`
	Hash         string       `json:"binding_hash,omitempty"`
}

func (b Binding) hash() (string, error) {
	b.Hash = ""
	return artifact.Hash(b)
}

func (r Run) bind(dir, controls string) error {
	return r.seal(dir, "recovery.json", controls, false)
}

func (r Run) seal(dir, name, controls string, preparing bool) error {
	b := Binding{FormatVersion: RecoveryVersion, RunVersion: r.FormatVersion, Identity: r.Identity,
		IdentityHash: r.IdentityHash, ControlHash: controls, Tables: r.Tables, Preparing: preparing}
	var err error
	b.Hash, err = b.hash()
	if err != nil || !b.valid() {
		return artifact.ErrInvalid
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil || artifact.WriteNew(filepath.Join(dir, name), append(data, '\n')) != nil {
		return artifact.ErrInvalid
	}
	return nil
}

func digest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32
}

func (b Binding) valid() bool {
	id, err := artifact.Hash(b.Identity)
	if err != nil || id != b.IdentityHash || b.FormatVersion < 1 || b.FormatVersion > RecoveryVersion || b.FormatVersion == 1 && b.Preparing || b.RunVersion != FormatVersion ||
		b.RunID == "" || b.Encoding == "" || b.Encoding != capture.EncodingFor(b.Rules) || b.Strategy != "prepared_row" ||
		b.Tables == nil || b.Preparing && (b.ControlHash != "" || len(b.Tables) != 0) || !b.Preparing && !digest(b.ControlHash) {
		return false
	}
	if !b.validGenerations() {
		return false
	}
	sum, err := b.hash()
	return err == nil && sum == b.Hash
}

func ReadBinding(dir string) (Binding, error) {
	base, err := readBinding(dir, "recovery.json", false)
	if err != nil || len(base.Retired) != 0 {
		return Binding{}, artifact.ErrInvalid
	}
	if base.FormatVersion < RecoveryVersion {
		return base, nil
	}
	if _, err := os.Lstat(filepath.Join(dir, generationFile)); errors.Is(err, os.ErrNotExist) {
		return base, nil
	}
	current, err := readBinding(dir, generationFile, false)
	if err != nil || len(current.Retired) == 0 || current.originalHash() != base.Hash {
		return Binding{}, artifact.ErrInvalid
	}
	return current, nil
}

// Never fall back on an invalid or torn binding. The target independently
// rejects a preparation binding once the job has left PREPARING.
func ReadResumeBinding(dir string) (Binding, error) {
	if _, err := os.Lstat(filepath.Join(dir, "recovery.json")); errors.Is(err, os.ErrNotExist) {
		return readBinding(dir, "preparation.json", true)
	}
	return ReadBinding(dir)
}

func readBinding(dir, name string, preparing bool) (Binding, error) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return Binding{}, artifact.ErrInvalid
	}
	data, err := artifact.ReadFile(filepath.Join(dir, name), 64<<20)
	var b Binding
	if err != nil || artifact.Decode(data, &b) != nil || b.Preparing != preparing || !b.valid() {
		return Binding{}, artifact.ErrInvalid
	}
	return b, nil
}

// ValidateInputs is shared with independent verification. The plan and
// capture have already been opened using the externally bound approvals.
// An explicit empty table list is only valid for a sequence-only manifest.
func (r Run) ValidateInputs(p plan.Plan, m capture.Manifest) error {
	if err := r.validateApproval(p, m); err != nil || len(r.Tables) != len(m.Tables) {
		return artifact.ErrInvalid
	}
	for i, t := range m.Tables {
		g := r.Tables[i]
		if g.TableID != t.ID || g.PhysicalID <= 0 || g.Number < 1 || g.Number != 1 && t.Whole == nil {
			return artifact.ErrInvalid
		}
	}
	return nil
}

func (r Run) validateApproval(p plan.Plan, m capture.Manifest) error {
	if p.Policy.Consistency != "frozen_writes" || m.Validate(p) != nil ||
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
	return nil
}

// A missing or torn local checkpoint is recoverable. Do not overwrite a
// different run or silently downgrade a recognizable protocol version.
func (b Binding) cache(dir string) (Run, string, error) {
	raw, err := artifact.ReadFile(filepath.Join(dir, "run.json"), 64<<20)
	if errors.Is(err, os.ErrNotExist) {
		return Run{}, "missing", nil
	}
	if err != nil {
		return Run{}, "", artifact.ErrInvalid
	}
	var r Run
	if artifact.Decode(raw, &r) != nil {
		if json.Valid(raw) && bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
			// Missing fields are cache corruption. Preserve any explicit
			// mismatch, even when progress fields cannot be decoded.
			header := struct {
				Version int `json:"format_version"`
				Identity
				IdentityHash string       `json:"identity_hash"`
				Tables       []Generation `json:"tables"`
			}{b.RunVersion, b.Identity, b.IdentityHash, slices.Clone(b.Tables)}
			if json.Unmarshal(raw, &header) != nil || header.Version != b.RunVersion || header.Identity != b.Identity ||
				header.IdentityHash != b.IdentityHash || !b.knownTables(header.Tables) {
				return Run{}, "identity_mismatch", nil
			}
		}
		return Run{}, "corrupt", nil
	}
	if r.FormatVersion != b.RunVersion || r.Identity != b.Identity || r.IdentityHash != b.IdentityHash {
		return Run{}, "identity_mismatch", nil
	}
	if !slices.Equal(r.Tables, b.Tables) {
		// The new binding can reach disk before the first LOADING cache.
		if r.Status == "PREPARING" && len(r.Tables) == 0 && !b.Preparing || b.knownTables(r.Tables) {
			return Run{}, "stale", nil
		}
		return Run{}, "identity_mismatch", nil
	}
	if !validStatus(r.Status) || r.ReadyForCutover != (r.Status == "READY_FOR_CUTOVER") ||
		r.AttemptID == "" || r.AttemptID == r.RunID || r.CompletedChunks < 0 || r.LoadedRows < 0 {
		return Run{}, "corrupt", nil
	}
	for _, id := range r.UnknownChunks {
		if !digest(id) {
			return Run{}, "corrupt", nil
		}
	}
	return r, "present", nil
}
