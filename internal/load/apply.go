package load

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

// Apply requires a guarded, empty destination and a freshly validated
// capture. The target remains authoritative if a local status write fails.
func Apply(ctx context.Context, dir string, src *capture.Reader, m capture.Manifest, dst Destination) (run Run, err error) {
	if err := m.Validate(src.Plan); err != nil {
		return Run{}, err
	}
	if err := src.CheckInput(m, dir); err != nil {
		return Run{}, err
	}
	if err := src.CheckWriteLimits(m); err != nil {
		return Run{}, err
	}
	if err := dst.Quiescent(ctx); err != nil {
		return Run{}, err
	}
	// A busy worker holds a target transaction while streaming from the
	// source. Never start more workers than can own such a session.
	reader := *src
	reader.Limits.Workers = min(reader.Limits.Workers, dst.MaxWorkers())
	if reader.Limits.Workers < 1 {
		return Run{}, capture.ErrLimit
	}
	run, err = start(dir, &reader, m, dst)
	if err != nil {
		return Run{}, err
	}
	defer func() { err = run.recordFailure(dir, err) }()
	if err := reader.TrackSource(dir); err != nil {
		return run, err
	}
	b, err := run.prepare(ctx, dir, &reader, m, dst)
	if err != nil {
		return run, err
	}
	ledger, err := dst.InspectLoad(ctx, dir, &b, reader.Plan, m, reader.CheckFreeze)
	if err != nil {
		return run, err
	}
	err = run.continueLoad(ctx, dir, &reader, m, dst, ledger)
	return run, err
}

// A PREPARING job cannot own any row claims. Seal the physical binding
// before InspectLoad can promote it to LOADING, including on resume.
func (r *Run) prepare(ctx context.Context, dir string, src *capture.Reader, m capture.Manifest, dst Destination) (Binding, error) {
	if err := dst.Quiescent(ctx); err != nil {
		return Binding{}, err
	}
	gens, controls, err := dst.Prepare(ctx, dir, r.Identity, src.Plan, m, src.CheckFreeze)
	if err != nil {
		return Binding{}, err
	}
	prepared := *r
	prepared.Tables = gens
	if err := prepared.ValidateInputs(src.Plan, m); err != nil {
		return Binding{}, err
	}
	// A repeated preparation can follow a failed attempt with an empty
	// generation list. Leave a recognizable cache across the seal boundary.
	if r.Status != "PREPARING" {
		if err := r.save(dir, "PREPARING"); err != nil {
			return Binding{}, err
		}
	}
	if err := prepared.bind(dir, controls); err != nil {
		return Binding{}, err
	}
	r.Tables = gens
	return ReadBinding(dir)
}

func (r *Run) recordFailure(dir string, err error) error {
	if err == nil {
		return nil
	}
	state := "PAUSED"
	if len(r.UnknownChunks) != 0 || errors.Is(err, ErrUnknown) || errors.Is(err, ErrGuard) {
		state = "RECOVERY_REQUIRED"
	}
	return errors.Join(err, r.save(dir, state))
}

func (r *Run) continueLoad(ctx context.Context, dir string, src *capture.Reader, m capture.Manifest, dst Loader, ledger Ledger) error {
	if r.Status != "LOADING" {
		if err := r.save(dir, "LOADING"); err != nil {
			return err
		}
	}
	entries := src.Plan.Tables()
	for i, table := range m.Tables {
		if ledger.Published[table.ID] {
			continue
		}
		if table.Whole != nil {
			if err := r.loadWhole(ctx, dir, src, m, dst, i, entries[i], ledger); err != nil {
				return err
			}
		} else if err := r.loadTable(ctx, src, dst, entries[i], r.Tables[i], table, ledger); err != nil {
			return err
		}
		if err := r.save(dir, "LOADING"); err != nil {
			return err
		}
	}
	// Install local constraints before any foreign key can reference them.
	for _, foreign := range []bool{false, true} {
		for i, entry := range entries {
			if !foreign && entry.Direct == nil {
				continue
			}
			if err := src.CheckSource(ctx); err != nil {
				return err
			}
			if err := dst.Finalize(ctx, entry, r.Tables[i], foreign, src.CheckFreeze); err != nil {
				return err
			}
		}
	}
	if err := src.CheckSource(ctx); err != nil {
		return err
	}
	if len(m.Generators) > 0 {
		if err := src.CheckGenerators(ctx); err != nil {
			return err
		}
		if err := dst.FinalizeGenerators(ctx, src.Plan, m, r.Tables); err != nil {
			return err
		}
		if err := src.CheckGenerators(ctx); err != nil {
			return err
		}
	}
	if len(src.Plan.ViewOrder) > 0 {
		views, ok := dst.(interface {
			FinalizeViews(context.Context, plan.Plan, func() error) error
		})
		if !ok {
			return ErrViewPreflight
		}
		if err := views.FinalizeViews(ctx, src.Plan, src.CheckFreeze); err != nil {
			return err
		}
		if err := src.CheckSource(ctx); err != nil {
			return err
		}
	}
	if err := dst.Loaded(ctx, len(m.Tables), r.CompletedChunks, r.LoadedRows); err != nil {
		return err
	}
	if err := r.save(dir, "DATA_LOADED"); err != nil {
		// The database has already committed. Do not describe this as a
		// paused load just because the local cache could not be replaced.
		return errors.Join(ErrUnknown, err)
	}
	return nil
}

func watchWrites(parent context.Context, src *capture.Reader, dst Loader, work func(context.Context) error) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	// Watch the lock and operator evidence even during a long read. Never
	// reacquire an interrupted controller lock or silently retry an UNKNOWN.
	stopWatch := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := src.CheckFreeze(); err != nil {
					cancel(err)
					return
				}
				if err := dst.Check(ctx); err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	err := work(ctx)
	close(stopWatch)
	<-stopped
	// Preserve guard loss even if a cancelled operation surfaced a less
	// specific driver error first.
	return errors.Join(err, context.Cause(ctx))
}

func (r *Run) loadTable(parent context.Context, src *capture.Reader, dst Loader, entry plan.Entry, g Generation, table capture.Table, ledger Ledger) error {
	err := watchWrites(parent, src, dst, func(ctx context.Context) error {
		var progress sync.Mutex
		return dispatch(ctx, r.Workers, table.Chunks, func(ctx context.Context, c capture.Chunk) error {
			if ledger.Completed[c.ID] {
				return nil
			}
			err := r.Identity.write(ctx, src, dst, entry, g, table, c)
			progress.Lock()
			defer progress.Unlock()
			if err == nil {
				r.CompletedChunks++
				r.LoadedRows += c.Rows
				operation.Confirmed(ctx, r.LoadedRows)
			} else if errors.Is(err, ErrUnknown) {
				r.UnknownChunks = append(r.UnknownChunks, c.ID)
			}
			return err
		})
	})
	if err != nil {
		return err
	}
	if err := src.CheckSource(parent); err != nil {
		return err
	}
	return dst.CompleteTable(parent, g, table)
}

// Stop scheduling on the first error. Wait for every in-flight transaction
// because an uncertain commit must take priority over an earlier error.
func dispatch(parent context.Context, limit int, chunks []capture.Chunk, write func(context.Context, capture.Chunk) error) error {
	if limit < 1 {
		return capture.ErrLimit
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	jobs := make(chan capture.Chunk)
	var workers sync.WaitGroup
	var unknown sync.Once
	var ambiguous error
	for range min(limit, len(chunks)) {
		workers.Go(func() {
			for c := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := write(ctx, c); err != nil {
					if errors.Is(err, operation.ErrStopping) {
						return
					}
					if errors.Is(err, ErrUnknown) || errors.Is(err, ErrGuard) {
						unknown.Do(func() { ambiguous = err })
					}
					cancel(err)
					return
				}
			}
		})
	}
send:
	for _, c := range chunks {
		select {
		case <-operation.Stopping(ctx):
			break send
		case <-ctx.Done():
			break send
		case jobs <- c:
		}
	}
	close(jobs)
	workers.Wait()
	if ambiguous != nil {
		return errors.Join(ambiguous, context.Cause(ctx))
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	select {
	case <-operation.Stopping(ctx):
		return operation.ErrStopping
	default:
		return nil
	}
}

func (id Identity) write(ctx context.Context, src *capture.Reader, dst Loader, entry plan.Entry, g Generation, table capture.Table, c capture.Chunk) error {
	work, err := id.Work(entry, g, c)
	if err != nil {
		return err
	}
	result, err := writeChunk(ctx, src, dst, work, func(ctx context.Context, write target.Writer[capture.Row]) (target.Draft, error) {
		return src.Transfer(ctx, entry, table, c, write)
	})
	if err != nil {
		return err
	}
	if (result.State != target.Committed && result.State != target.AlreadyDone) ||
		result.Receipt.Rows != c.Rows || result.Receipt.Digest != c.Digest {
		return artifact.ErrInvalid
	}
	return nil
}
