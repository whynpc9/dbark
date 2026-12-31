package load

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

// Apply requires a guarded, empty destination and a freshly validated
// capture. The target remains authoritative if a local status write fails.
func Apply(ctx context.Context, dir string, src *capture.Reader, m capture.Manifest, dst Destination) (run Run, err error) {
	if err := m.Validate(src.Plan); err != nil {
		return Run{}, err
	}
	if err := src.CheckEpoch(m.Epoch); err != nil {
		return Run{}, err
	}
	if err := dst.Check(ctx); err != nil {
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
	if err = dst.Bootstrap(ctx, run.Identity); err != nil {
		return run, err
	}
	for _, entry := range src.Plan.Generators() {
		if entry.Kind == "sequence" {
			if err = src.CheckFreeze(); err != nil {
				return run, err
			}
			if err = dst.CreateSequence(ctx, entry); err != nil {
				return run, err
			}
		}
	}
	for _, entry := range src.Plan.Tables() {
		if err = src.CheckFreeze(); err != nil {
			return run, err
		}
		ddl, e := m.CreateTable(src.Plan, entry)
		if e != nil {
			return run, e
		}
		physical, e := dst.Create(ctx, entry, ddl)
		if e != nil {
			return run, e
		}
		run.Tables = append(run.Tables, Generation{TableID: entry.StableID, Number: 1, PhysicalID: physical})
	}
	controls, err := dst.ControlHash(ctx)
	if err != nil {
		return run, err
	}
	if err := run.save(dir, "LOADING"); err != nil {
		return run, err
	}
	if err := run.bind(dir, controls); err != nil {
		return run, err
	}
	err = run.continueLoad(ctx, dir, &reader, m, dst, Ledger{})
	return run, err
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
		if err := r.loadTable(ctx, src, dst, entries[i], r.Tables[i], table, ledger); err != nil {
			return err
		}
		if err := r.save(dir, "LOADING"); err != nil {
			return err
		}
	}
	for i, entry := range entries {
		if err := src.CheckFreeze(); err != nil {
			return err
		}
		if err := dst.Finalize(ctx, entry, r.Tables[i]); err != nil {
			return err
		}
	}
	if err := src.CheckFreeze(); err != nil {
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

func (r *Run) loadTable(parent context.Context, src *capture.Reader, dst Loader, entry plan.Entry, g Generation, table capture.Table, ledger Ledger) error {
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
	var progress sync.Mutex
	err := dispatch(ctx, r.Workers, table.Chunks, func(ctx context.Context, c capture.Chunk) error {
		if ledger.Completed[c.ID] {
			return nil
		}
		err := r.Identity.write(ctx, src, dst, entry, g, c)
		progress.Lock()
		defer progress.Unlock()
		if err == nil {
			r.CompletedChunks++
			r.LoadedRows += c.Rows
		} else if errors.Is(err, ErrUnknown) {
			r.UnknownChunks = append(r.UnknownChunks, c.ID)
		}
		return err
	})
	close(stopWatch)
	<-stopped
	if err != nil {
		return err
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err := src.CheckFreeze(); err != nil {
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
		case <-ctx.Done():
			break send
		case jobs <- c:
		}
	}
	close(jobs)
	workers.Wait()
	if ambiguous != nil {
		return ambiguous
	}
	return context.Cause(ctx)
}

func (id Identity) write(ctx context.Context, src *capture.Reader, dst Loader, entry plan.Entry, g Generation, c capture.Chunk) error {
	if err := src.CheckFreeze(); err != nil {
		return err
	}
	work, err := id.Work(entry, g, c)
	if err != nil {
		return err
	}
	result, err := target.WriteClaimed(ctx, dst.Store(work), work.Key, func(write target.Writer[capture.Row]) (target.Draft, error) {
		return src.Transfer(ctx, entry, c, write)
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
