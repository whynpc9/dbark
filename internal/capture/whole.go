package capture

import (
	"context"
	"os"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/value"
)

// whole scans the original values in an arbitrary order. Only encrypted
// pages of fixed-size hashes spill to disk. No row data is spooled.
func (r *Reader) whole(ctx context.Context, purpose scanPurpose, o plan.Entry, t Table, observed []Domain, visit func(decoded) error) (multiset.Summary, error) {
	root, err := multiset.OpenSpool(r.SpoolDir)
	if err != nil {
		return multiset.Summary{}, err
	}
	defer root.Close()
	enc, err := value.NewVersion(r.Plan.CanonicalVersion(), o.StableID, r.Plan.Rules, o.Columns)
	if err != nil {
		return multiset.Summary{}, err
	}
	count, err := r.checkedCount(ctx, purpose, o, t.Rows)
	if err != nil {
		return multiset.Summary{}, err
	}
	return multiset.Measure(ctx, root, r.Limits, r.Plan.Verification.BucketBits, enc, count, func(add func([]any) error) error {
		return r.scanHeap(ctx, purpose, o, t, observed, func(row decoded) error {
			if err := add(row.original); err != nil {
				return err
			}
			if visit != nil {
				return visit(row)
			}
			return nil
		})
	})
}

// A heap has no comparable prefix digest. The scanner checks column
// bounds as rows arrive. Check row counts even for legacy captures
// without column statistics, and compare complete totals at normal EOF.
func (r *Reader) scanHeap(ctx context.Context, purpose scanPurpose, o plan.Entry, t Table, observed []Domain, visit func(decoded) error) error {
	var seen int64
	evidence := scanEvidence{purpose, observed, t.Preflight}
	err := r.scan(ctx, o, Chunk{}, evidence, func(_ int64, row decoded) error {
		if purpose != preflightRows && seen == t.Rows {
			if err := r.contentDrift(purpose); err != nil {
				return err
			}
		}
		seen++
		return visit(row)
	})
	if err != nil || purpose == preflightRows || seen > t.Rows {
		return err
	}
	if seen < t.Rows || !slices.Equal(observed, t.Preflight) {
		return r.contentDrift(purpose)
	}
	return nil
}

func (t Table) matchesWhole(measured multiset.Summary, observed []Domain) bool {
	digest := t.SpoolDigest
	if t.Whole != nil {
		digest = t.Whole.Digest
	}
	return digest != "" && measured.Scanned == t.Rows && measured.ExactCount == t.Rows &&
		measured.Digest == digest && slices.Equal(observed, t.Preflight)
}

// TransferWhole uses one cursor from its first row through normal EOF.
// Batches have no stable correspondence to any other scan. A successful
// return is the only signal that the caller may seal table completion.
func (r Reader) TransferWhole(ctx context.Context, o plan.Entry, t Table, commit func([]Row, string) error) error {
	if o.Direct == nil || t.Whole == nil || t.ID != o.StableID {
		return artifact.ErrInvalid
	}
	limit := min(r.Limits.BatchBytes, r.Limits.ChunkMaxBytes)
	maxRows := min(o.BatchRows(r.Limits.BatchRows, r.Profile), r.Plan.Chunking.TargetRows)
	if maxRows < 1 {
		return ErrLimit
	}
	meter := r.transactions(o, false)
	var batch []Row
	read, report := operation.RowCounter(ctx)
	defer report()
	var used int64
	d := newDigest(t.ID)
	flush := func() error {
		if err := r.CheckFreeze(); err != nil {
			return err
		}
		report()
		if err := commit(batch, d.sum()); err != nil {
			return err
		}
		clear(batch)
		batch, used, d = batch[:0], 0, newDigest(t.ID)
		return nil
	}
	observed := domains(o)
	full, err := r.whole(ctx, transferRows, o, t, observed, func(row decoded) error {
		read()
		if err := meter.add(row); err != nil {
			return err
		}
		charge := row.charge()
		if len(batch) >= maxRows || charge > limit-used {
			if err := flush(); err != nil {
				return err
			}
		}
		if err := d.add(row.original); err != nil {
			return err
		}
		batch = append(batch, row.projected)
		used += charge
		return nil
	})
	if err != nil {
		return err
	}
	if !t.matchesWhole(full, observed) {
		return r.invalidate(artifact.ErrInvalid)
	}
	// Also commit an explicit zero-row receipt for an empty heap.
	return flush()
}

// MeasureSource is shared by the publication gate and final verification.
// Transformations need a separate comparison of the original values, so
// changed input cannot hide behind identical projected output.
func (r *Reader) MeasureSource(ctx context.Context, root *os.Root, enc value.Encoder, o plan.Entry, t Table) (multiset.Summary, bool, error) {
	return r.MeasureSourceRows(ctx, root, enc, o, t, nil)
}

// MeasureSourceRows exposes the approved projection for a diagnostic pass
// while retaining all original-value checks and independent source proofs.
func (r *Reader) MeasureSourceRows(ctx context.Context, root *os.Root, enc value.Encoder, o plan.Entry, t Table, observe func([]any) error) (multiset.Summary, bool, error) {
	unordered := o.Direct != nil || o.Spool
	same := false
	var peak int64
	transformed := slices.ContainsFunc(o.Mappings, func(m plan.Mapping) bool { return m.Transform != nil })
	if unordered && transformed {
		observed := domains(o)
		raw, err := r.whole(ctx, compareRows, o, t, observed, nil)
		if err != nil {
			return raw, false, err
		}
		same, peak = t.matchesWhole(raw, observed), raw.Peak
		// Record an original-value mismatch before a second scan, even
		// if the approved transformation hides the differing values.
		if !same {
			if err := r.recordBreak(); err != nil {
				return raw, false, err
			}
		}
	}
	count, err := r.checkedCount(ctx, compareRows, o, t.Rows)
	if err != nil {
		return multiset.Summary{}, false, err
	}
	observed := domains(o)
	left, err := multiset.Measure(ctx, root, r.Limits, r.Plan.Verification.BucketBits, enc, count, func(visit func([]any) error) error {
		if observe != nil {
			add := visit
			visit = func(row []any) error {
				if err := add(row); err != nil {
					return err
				}
				return observe(row)
			}
		}
		if unordered {
			return r.scanHeap(ctx, compareRows, o, t, observed, func(d decoded) error { return visit(d.projected) })
		}
		var err error
		same, err = r.FullScan(ctx, o, t, visit)
		return err
	})
	left.Peak = max(left.Peak, peak)
	if err != nil {
		return left, false, err
	}
	if unordered {
		if !transformed {
			same = t.matchesWhole(left, observed)
		} else {
			same = same && left.Scanned == t.Rows && slices.Equal(observed, t.Preflight)
		}
	}
	if r.offline() {
		same = same && left.Evidence == r.archive.tables[o.StableID].Proof
	} else if !same || left.ExactCount != t.Rows || left.Scanned != t.Rows {
		same = false
		err = r.recordBreak()
	}
	return left, same, err
}
