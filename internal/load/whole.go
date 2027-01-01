package load

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/value"
)

// A batch is scoped to one physical attempt. The ordinal makes readback
// deterministic without retaining all descriptors or assuming source order.
func (g Generation) BatchID(ordinal int) string {
	sum, _ := artifact.Hash(g)
	return fmt.Sprintf("%016x%s", ordinal, sum[:48])
}

// Batches binds the complete ordered list of committed descriptors to the
// table receipt. Each descriptor already includes the run, capture, physical
// generation, row count and batch digest. No part is a source cursor.
type Batches struct {
	Count int
	Rows  int64
	Chain string
}

func (b *Batches) Add(w Work) error {
	c := w.Chunk
	if c.ID != w.Generation.BatchID(b.Count) || c.Rows < 0 || !digest(c.Digest) ||
		b.Count == math.MaxInt32 || c.Rows > math.MaxInt64-b.Rows ||
		b.Count > 0 && (c.Rows == 0 || b.Rows == 0) {
		return target.ErrReceipt
	}
	b.Count++
	b.Rows += c.Rows
	b.Chain, _ = artifact.Hash([2]string{b.Chain, w.Key.Descriptor})
	return nil
}

func (b Batches) ManifestHash(t capture.Table) (string, error) {
	if t.Whole == nil || b.Count < 1 || b.Rows != t.Rows || !digest(b.Chain) {
		return "", target.ErrReceipt
	}
	return artifact.Hash(struct {
		Table   capture.Table
		Batches Batches
	}{t, b})
}

// Only complete table receipts survive an attempt. All other batches are
// reconciled under the writer barrier and remain with the retired table.
func (r *Run) loadWhole(ctx context.Context, dir string, src *capture.Reader, m capture.Manifest, dst Loader, i int, o plan.Entry, ledger Ledger) error {
	t, g := m.Tables[i], r.Tables[i]
	proof, complete := ledger.Sealed[t.ID]
	if !complete {
		stage, current, err := dst.BeginWhole(ctx, dir, src.Plan, m, o, g, src.CheckFreeze)
		if err != nil {
			return err
		}
		g, r.Tables[i] = current, current
		if err := r.save(dir, "LOADING"); err != nil {
			return err
		}
		err = watchWrites(ctx, src, dst, func(ctx context.Context) error {
			return src.TransferWhole(ctx, o, t, func(rows []capture.Row, sum string) error {
				c := capture.Chunk{ID: g.BatchID(proof.Count), Rows: int64(len(rows)), Digest: sum}
				w, err := r.Work(stage, g, c)
				if err != nil {
					return err
				}
				out, err := writeChunk(ctx, src, dst, w, func(ctx context.Context, write target.Writer[capture.Row]) (target.Draft, error) {
					if err := write(rows...); err != nil {
						return target.Draft{}, err
					}
					if err := src.CheckFreeze(); err != nil {
						return target.Draft{}, err
					}
					return target.Draft{Rows: c.Rows, Digest: sum, EOF: true}, nil
				})
				if err != nil {
					if errors.Is(err, ErrUnknown) {
						r.UnknownChunks = append(r.UnknownChunks, c.ID)
					}
					return err
				}
				if out.State != target.Committed || out.Receipt.Rows != c.Rows || out.Receipt.Digest != sum {
					return target.ErrReceipt
				}
				if err := proof.Add(w); err != nil {
					return err
				}
				r.CompletedChunks++
				r.LoadedRows += c.Rows
				operation.Confirmed(ctx, r.LoadedRows)
				return nil
			})
		})
		if err != nil {
			return err
		}
		if err := src.CheckSource(ctx); err != nil {
			return err
		}
		if err := dst.CompleteWhole(ctx, g, t, proof); err != nil {
			return err
		}
	}
	return dst.PublishWhole(ctx, o, g, t, proof, src.CheckFreeze, func(stage plan.Entry) error {
		return watchWrites(ctx, src, dst, func(ctx context.Context) error {
			return verifyWhole(ctx, src, dst, o, stage, t)
		})
	})
}

// Verify the exact stage before the rename. Both scans and both counts are
// independent of the receipt stream, including when resuming after EOF.
func verifyWhole(ctx context.Context, src *capture.Reader, dst Loader, o, stage plan.Entry, t capture.Table) error {
	root, err := multiset.OpenSpool(src.SpoolDir)
	if err != nil {
		return err
	}
	defer root.Close()
	enc, err := value.NewVersion(src.Plan.CanonicalVersion(), o.StableID, src.Plan.Rules, o.Columns)
	if err != nil {
		return err
	}
	left, same, err := src.MeasureSource(ctx, root, enc, o, t)
	if err != nil {
		return err
	}
	if !same || left.ExactCount != t.Rows || left.Scanned != t.Rows {
		return artifact.ErrInvalid
	}
	count, err := dst.Count(ctx, stage)
	if err != nil {
		return err
	}
	right, err := multiset.Measure(ctx, root, src.Limits, src.Plan.Verification.BucketBits, enc, count, func(visit func([]any) error) error {
		return dst.Scan(ctx, stage, src.TargetRows(stage, visit))
	})
	if err != nil {
		return err
	}
	if left.Evidence != right.Evidence {
		return target.ErrIncomplete
	}
	return src.CheckFreeze()
}
