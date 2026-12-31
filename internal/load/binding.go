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

const RecoveryVersion = 1

// Binding is written once, after DDL and before the first claim. It contains
// no progress and grants no authority to skip a chunk. A missing run.json
// must never let a caller adopt an arbitrary job from the configured schema.
type Binding struct {
	FormatVersion int `json:"format_version"`
	RunVersion    int `json:"run_version"`
	Identity
	IdentityHash string       `json:"identity_hash"`
	ControlHash  string       `json:"control_hash"`
	Tables       []Generation `json:"tables"`
	Hash         string       `json:"binding_hash,omitempty"`
}

func (b Binding) hash() (string, error) {
	b.Hash = ""
	return artifact.Hash(b)
}

func (r Run) bind(dir, controls string) error {
	b := Binding{RecoveryVersion, r.FormatVersion, r.Identity, r.IdentityHash, controls, r.Tables, ""}
	var err error
	b.Hash, err = b.hash()
	if err != nil || !b.valid() {
		return artifact.ErrInvalid
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil || artifact.WriteNew(filepath.Join(dir, "recovery.json"), append(data, '\n')) != nil {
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
	if err != nil || id != b.IdentityHash || b.FormatVersion != RecoveryVersion || b.RunVersion != FormatVersion ||
		b.RunID == "" || b.Encoding == "" || b.Encoding != capture.EncodingFor(b.Rules) || b.Strategy != "prepared_row" ||
		!digest(b.ControlHash) || b.Tables == nil {
		return false
	}
	for _, g := range b.Tables {
		if !digest(g.TableID) || g.Number != 1 || g.PhysicalID <= 0 {
			return false
		}
	}
	sum, err := b.hash()
	return err == nil && sum == b.Hash
}

func ReadBinding(dir string) (Binding, error) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return Binding{}, artifact.ErrInvalid
	}
	data, err := artifact.ReadFile(filepath.Join(dir, "recovery.json"), 64<<20)
	var b Binding
	if err != nil || artifact.Decode(data, &b) != nil || !b.valid() {
		return Binding{}, artifact.ErrInvalid
	}
	return b, nil
}

// ValidateInputs is shared with independent verification. The plan and
// capture have already been opened using the externally bound approvals.
// An explicit empty table list is only valid for a sequence-only manifest.
func (r Run) ValidateInputs(p plan.Plan, m capture.Manifest) error {
	if p.Policy.Consistency != "frozen_writes" || m.Validate(p) != nil || len(r.Tables) != len(m.Tables) ||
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
	for i, t := range m.Tables {
		g := r.Tables[i]
		if g.TableID != t.ID || g.PhysicalID <= 0 || g.Number != 1 {
			return artifact.ErrInvalid
		}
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
				header.IdentityHash != b.IdentityHash || !slices.Equal(header.Tables, b.Tables) {
				return Run{}, "identity_mismatch", nil
			}
		}
		return Run{}, "corrupt", nil
	}
	if r.FormatVersion != b.RunVersion || r.Identity != b.Identity || r.IdentityHash != b.IdentityHash || !slices.Equal(r.Tables, b.Tables) {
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
