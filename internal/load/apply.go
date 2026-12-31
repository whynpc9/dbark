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
	defer func() {
		if err != nil {
			state := "PAUSED"
			if errors.Is(err, ErrUnknown) || errors.Is(err, ErrGuard) {
				state = "RECOVERY_REQUIRED"
			}
			err = errors.Join(err, run.save(dir, state))
		}
	}()
	if err = dst.Bootstrap(ctx, run.Identity); err != nil {
		return run, err
	}
	for _, entry := range src.Plan.Objects {
		if err = src.CheckFreeze(); err != nil {
			return run, err
		}
		ddl, e := src.Plan.CreateTable(entry)
		if e != nil {
			return run, e
		}
		physical, e := dst.Create(ctx, entry, ddl)
		if e != nil {
			return run, e
		}
		run.Tables = append(run.Tables, Generation{TableID: entry.StableID, Number: 1, PhysicalID: physical})
	}
	if err = run.save(dir, "LOADING"); err != nil {
		return run, err
	}
	for i, table := range m.Tables {
		if err = run.loadTable(ctx, &reader, dst, src.Plan.Objects[i], run.Tables[i], table); err != nil {
			return run, err
		}
		run.CompletedChunks += len(table.Chunks)
		run.LoadedRows += table.Rows
	}
	if err = src.CheckFreeze(); err != nil {
		return run, err
	}
	if err = dst.Loaded(ctx, len(m.Tables), run.CompletedChunks, run.LoadedRows); err != nil {
		return run, err
	}
	if err = run.save(dir, "DATA_LOADED"); err != nil {
		// The database has already committed. Do not describe this as a
		// paused load just because the local cache could not be replaced.
		return run, errors.Join(ErrUnknown, err)
	}
	return run, nil
}

func (r Run) loadTable(parent context.Context, src *capture.Reader, dst Destination, entry plan.Entry, g Generation, table capture.Table) error {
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
	err := dispatch(ctx, r.Workers, table.Chunks, func(ctx context.Context, c capture.Chunk) error {
		return r.write(ctx, src, dst, entry, g, c)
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

func (r Run) write(ctx context.Context, src *capture.Reader, dst Destination, entry plan.Entry, g Generation, c capture.Chunk) error {
	if err := src.CheckFreeze(); err != nil {
		return err
	}
	work, err := r.Identity.Work(entry, g, c)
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
