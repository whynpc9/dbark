// Package load schedules sealed ranges and whole-table attempts. Only the
// destination adapter can access the transaction owning data and receipt.
package load

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/failure"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

const FormatVersion = 1

var (
	ErrConflict          = errors.New("target namespace unavailable or already in use")
	ErrUnknown           = failure.ErrUnknown
	ErrGuard             = failure.ErrGuard
	ErrIndexPrivilege    = errors.New("target CREATE INDEX privilege not verified")
	ErrViewPrivilege     = errors.New("target CREATE VIEW privilege not verified")
	ErrViewPreflight     = errors.New("target view compilation preflight unavailable or failed before loading")
	ErrSequencePrivilege = errors.New("target CREATE SEQUENCE privilege not verified")
)

type DestinationID struct {
	Namespace      string `json:"namespace"`
	NamespaceKey   string `json:"namespace_key"`
	TargetIdentity string `json:"target_identity"`
}

type Identity struct {
	RunID    string `json:"run_id"`
	PlanHash string `json:"plan_hash"`
	// CaptureHash also binds the package ID, index, proofs and data file digests.
	CaptureHash    string `json:"capture_hash"`
	ProfileID      string `json:"profile_id"`
	SourceIdentity string `json:"source_identity"`
	EpochHash      string `json:"epoch_hash"`
	Encoding       string `json:"encoding_version"`
	Rules          string `json:"mapping_version"`
	Strategy       string `json:"write_strategy"`
	DestinationID
}

type Generation struct {
	TableID    string `json:"table_id"`
	Number     int    `json:"generation"`
	PhysicalID int64  `json:"physical_identity"`
}

type Run struct {
	FormatVersion   int    `json:"format_version"`
	Status          string `json:"status"`
	ReadyForCutover bool   `json:"ready_for_cutover"`
	Identity
	IdentityHash    string             `json:"identity_hash"`
	AttemptID       string             `json:"attempt_id"`
	Workers         int                `json:"workers"`
	BatchRows       int                `json:"batch_rows"`
	BatchBytes      int64              `json:"batch_bytes"`
	Resources       *capture.Resources `json:"resources,omitempty"`
	Tables          []Generation       `json:"tables"`
	CompletedChunks int                `json:"completed_chunks"`
	LoadedRows      int64              `json:"loaded_rows"`
	UnknownChunks   []string           `json:"unknown_chunks,omitempty"`
}

// Work binds a unique claim to its immutable input and the physical table.
type Work struct {
	Entry      plan.Entry
	Generation Generation
	Chunk      capture.Chunk
	Key        target.Key
}

func (id Identity) Work(t plan.Entry, g Generation, c capture.Chunk) (Work, error) {
	descriptor, err := artifact.Hash(struct {
		Identity
		Generation
		ChunkID string `json:"chunk_id"`
		Rows    int64  `json:"rows"`
		Digest  string `json:"digest"`
	}{id, g, c.ID, c.Rows, c.Digest})
	if err != nil {
		return Work{}, err
	}
	return Work{t, g, c, target.Key{ID: c.ID, Descriptor: descriptor}}, nil
}

// Only a whole-table transfer can rotate a generation while loading.
type Loader interface {
	ID() DestinationID
	MaxWorkers() int
	Check(context.Context) error
	Quiescent(context.Context) error
	Store(Work) target.Store[capture.Row]
	CompleteTable(context.Context, Generation, capture.Table) error
	BeginWhole(context.Context, string, plan.Plan, capture.Manifest, plan.Entry, Generation, func() error) (plan.Entry, Generation, error)
	CompleteWhole(context.Context, Generation, capture.Table, Batches) error
	PublishWhole(context.Context, plan.Entry, Generation, capture.Table, Batches, func() error, func(plan.Entry) error) error
	Count(context.Context, plan.Entry) (int64, error)
	Scan(context.Context, plan.Entry, func([]any) error) error
	Finalize(context.Context, plan.Entry, Generation, bool, func() error) error
	FinalizeGenerators(context.Context, plan.Plan, capture.Manifest, []Generation) error
	Loaded(context.Context, int, int, int64) error
	Close() error
}

type Destination interface {
	Loader
	Prepare(context.Context, string, Identity, plan.Plan, capture.Manifest, func() error) ([]Generation, string, error)
	InspectLoad(context.Context, string, *Binding, plan.Plan, capture.Manifest, func() error) (Ledger, error)
}

type Observer interface {
	Progress(context.Context, string, Binding) (Progress, error)
	Close() error
}

func (r *Run) save(dir, status string) error {
	r.Status = status
	r.ReadyForCutover = status == "READY_FOR_CUTOVER"
	return artifact.ReplaceJSON(filepath.Join(dir, "run.json"), r)
}

// Read validates the local identity, not its authority. Before advancing a
// run, the target must independently confirm the owner and physical tables.
func Read(dir string) (Run, error) {
	raw, err := artifact.ReadPrivate(dir, "run.json", 64<<20)
	var r Run
	if err != nil || artifact.Decode(raw, &r) != nil || r.FormatVersion != FormatVersion ||
		r.RunID == "" || r.AttemptID == "" || r.RunID == r.AttemptID || r.ReadyForCutover != (r.Status == "READY_FOR_CUTOVER") {
		return Run{}, artifact.ErrInvalid
	}
	hash, err := artifact.Hash(r.Identity)
	if err != nil || hash != r.IdentityHash {
		return Run{}, artifact.ErrInvalid
	}
	return r, nil
}

func (r *Run) VerificationState(dir, status string) error {
	switch status {
	case "VERIFYING", "BLOCKED", "SAMPLED", "READY_FOR_CUTOVER":
		return r.save(dir, status)
	}
	return artifact.ErrInvalid
}

func start(dir string, source *capture.Reader, m capture.Manifest, dest Destination) (Run, error) {
	sum, err := m.Hash()
	if err != nil {
		return Run{}, err
	}
	ep, err := artifact.Hash(m.Epoch)
	if err != nil {
		return Run{}, err
	}
	p := source.Plan
	r := Run{FormatVersion: FormatVersion, Identity: Identity{
		RunID: rand.Text(), PlanHash: p.PlanHash, CaptureHash: sum, ProfileID: p.Target.ProfileID,
		SourceIdentity: m.Epoch.SourceIdentity, EpochHash: ep, Encoding: m.Encoding,
		Rules: p.Rules, Strategy: "prepared_row", DestinationID: dest.ID(),
	}, AttemptID: rand.Text(), Workers: source.Limits.Workers, BatchRows: source.Limits.BatchRows,
		BatchBytes: source.Limits.BatchBytes, Resources: &source.Resources, Tables: []Generation{}}
	if r.Namespace != p.Target.Namespace || r.NamespaceKey == "" || r.TargetIdentity == "" {
		return Run{}, artifact.ErrInvalid
	}
	r.IdentityHash, err = artifact.Hash(r.Identity)
	if err != nil {
		return Run{}, err
	}
	root, err := artifact.NewPrivateRoot(dir)
	if err != nil {
		return Run{}, artifact.ErrInvalid
	}
	defer root.Close()
	if err := r.save(dir, "PREPARING"); err != nil {
		return Run{}, err
	}
	if err := r.seal(dir, "preparation.json", "", true); err != nil {
		return Run{}, err
	}
	return r, nil
}
