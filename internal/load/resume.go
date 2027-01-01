package load

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/target"
)

// The adapter returns only fully validated receipts and published tables.
// Tables are scheduled serially, chunks of one table may be concurrent.
type Ledger struct {
	Status    string
	Published map[string]bool
	Completed map[string]bool
	Sealed    map[string]Batches
}

func Resume(ctx context.Context, dir string, b Binding, src *capture.Reader, m capture.Manifest, dst Destination) (run Run, err error) {
	if !b.valid() || b.DestinationID != dst.ID() {
		return Run{}, artifact.ErrInvalid
	}
	reader := *src
	reader.Limits.Workers = min(reader.Limits.Workers, dst.MaxWorkers())
	if reader.Limits.Workers < 1 {
		return Run{}, capture.ErrLimit
	}
	run = Run{FormatVersion: b.RunVersion, Identity: b.Identity, IdentityHash: b.IdentityHash, Tables: b.Tables,
		AttemptID: rand.Text(), Workers: reader.Limits.Workers, BatchRows: reader.Limits.BatchRows, BatchBytes: reader.Limits.BatchBytes, Resources: &reader.Resources}
	validate := run.ValidateInputs
	if b.Preparing {
		validate = run.validateApproval
	}
	if err := validate(reader.Plan, m); err != nil {
		return Run{}, err
	}
	if err := reader.CheckInput(m, dir); err != nil {
		return Run{}, err
	}
	if err := reader.CheckWriteLimits(m); err != nil {
		return Run{}, err
	}
	previous, state, err := b.cache(dir)
	if err != nil || state == "identity_mismatch" {
		return Run{}, artifact.ErrInvalid
	}
	if err := reader.TrackSource(dir); err != nil {
		return Run{}, err
	}
	if b.Preparing {
		b, err = run.prepare(ctx, dir, &reader, m, dst)
		if err != nil {
			if errors.Is(err, artifact.ErrInvalid) {
				return Run{}, err
			}
			return run, run.recordFailure(dir, err)
		}
	}
	// An interrupted heap has no source position to probe. First drain all
	// writer sessions, including any whose commit is still in flight.
	if reader.Plan.Chunking.Strategy == "per_table" {
		if err := dst.Quiescent(ctx); err != nil {
			run.UnknownChunks = previous.UnknownChunks
			return run, run.recordFailure(dir, err)
		}
	}
	ledger, err := dst.InspectLoad(ctx, dir, &b, reader.Plan, m, reader.CheckFreeze)
	if err != nil {
		return Run{}, err
	}
	run.Tables = slices.Clone(b.Tables)
	if ledger.Status != "LOADING" && ledger.Status != "DATA_LOADED" {
		return Run{}, artifact.ErrInvalid
	}
	// Retain the previous attempt's unresolved diagnostics until the
	// corresponding keys have been serialized. They never control scheduling.
	uncertain := make(map[string]bool)
	for _, id := range previous.UnknownChunks {
		uncertain[id] = true
	}
	for _, t := range m.Tables {
		if proof, ok := ledger.Sealed[t.ID]; ok {
			run.CompletedChunks += proof.Count
			run.LoadedRows += proof.Rows
		}
		for _, c := range t.Chunks {
			if ledger.Completed[c.ID] {
				run.CompletedChunks++
				run.LoadedRows += c.Rows
			} else if uncertain[c.ID] {
				run.UnknownChunks = append(run.UnknownChunks, c.ID)
			}
		}
	}
	if err := dst.Check(ctx); err != nil {
		return Run{}, err
	}
	operation.Confirmed(ctx, run.LoadedRows)
	if err := reader.CheckSource(ctx); err != nil {
		return Run{}, err
	}
	if ledger.Status == "DATA_LOADED" {
		// The last attempt may have lost only the job update's response.
		if err := dst.Quiescent(ctx); err != nil {
			return run, run.recordFailure(dir, err)
		}
		err = run.save(dir, "DATA_LOADED")
		return run, err
	}
	if err := run.save(dir, "RECOVERY_REQUIRED"); err != nil {
		return Run{}, err
	}
	defer func() { err = run.recordFailure(dir, err) }()
	err = watchWrites(ctx, &reader, dst, func(ctx context.Context) error {
		return run.reconcile(ctx, &reader, m, dst, ledger)
	})
	if err != nil {
		return run, err
	}
	if err = dst.Quiescent(ctx); err != nil {
		return run, err
	}
	run.UnknownChunks = nil
	err = run.continueLoad(ctx, dir, &reader, m, dst, ledger)
	return run, err
}

// A killed controller may not have recorded ANY uncertain keys. Probe
// every absent key of the first unpublished table before starting workers.
// InspectLoad rejects receipts out of publication order. No later table
// can have been scheduled while this one's publication was outstanding.
func (r *Run) reconcile(ctx context.Context, src *capture.Reader, m capture.Manifest, dst Loader, ledger Ledger) error {
	entries := src.Plan.Tables()
	for i, t := range m.Tables {
		if ledger.Published[t.ID] {
			continue
		}
		for _, c := range t.Chunks {
			if ledger.Completed[c.ID] {
				continue
			}
			if err := src.CheckFreeze(); err != nil {
				return err
			}
			w, err := r.Work(entries[i], r.Tables[i], c)
			if err != nil {
				return err
			}
			outcome, err := target.Reconcile(ctx, dst.Store(w), w.Key)
			switch {
			case errors.Is(err, target.ErrReceipt), errors.Is(err, artifact.ErrInvalid):
				return err
			case err != nil || outcome.State == target.Unknown:
				if !slices.Contains(r.UnknownChunks, c.ID) {
					r.UnknownChunks = append(r.UnknownChunks, c.ID)
				}
				return errors.Join(ErrUnknown, err)
			case outcome.State == target.AlreadyDone:
				if outcome.Receipt.Rows != c.Rows || outcome.Receipt.Digest != c.Digest {
					return target.ErrReceipt
				}
				ledger.Completed[c.ID] = true
				r.CompletedChunks++
				r.LoadedRows += c.Rows
				operation.Confirmed(ctx, r.LoadedRows)
			case outcome.State != target.RolledBack:
				return target.ErrReceipt
			}
			if i := slices.Index(r.UnknownChunks, c.ID); i >= 0 {
				r.UnknownChunks = slices.Delete(r.UnknownChunks, i, i+1)
			}
		}
		break
	}
	return dst.Check(ctx)
}
