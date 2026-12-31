package capture

import (
	"context"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
)

// Count is independent of range discovery, transfer receipts and row iteration.
func (r *Reader) Count(ctx context.Context, o plan.Entry) (int64, error) {
	conn, err := r.pin(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	var n int64
	err = conn.QueryRowContext(ctx, "SELECT COUNT_BIG(*) FROM "+o.Qualified()).Scan(&n)
	return n, err
}

// FullScan never uses capture ranges as predicates. The caller gets every
// row for its independent content comparison. As a separate freeze check,
// reconstruct the transfer digests from that same complete, ordered stream.
func (r *Reader) FullScan(ctx context.Context, o plan.Entry, sealed Table, visit func([]any) error) (bool, error) {
	i := 0
	d := newDigest(o.StableID)
	same := true
	err := r.Scan(ctx, o, Chunk{}, func(key int64, row Row, _ int64) error {
		if err := visit(row); err != nil {
			return err
		}
		if !same || i >= len(sealed.Chunks) {
			same = false
			return nil
		}
		if err := d.add(row); err != nil {
			return err
		}
		want := sealed.Chunks[i]
		if d.rows == want.Rows {
			same = d.sum() == want.Digest && (want.Through == nil || *want.Through == key)
			i++
			d = newDigest(o.StableID)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if sealed.Rows == 0 {
		return len(sealed.Chunks) == 1 && d.rows == 0 && d.sum() == sealed.Chunks[0].Digest, nil
	}
	return same && i == len(sealed.Chunks) && d.rows == 0, nil
}

// Recheck the epoch, source identity and approved schema after verification.
func (r *Reader) Recheck(ctx context.Context, c config.Config) error {
	fresh := *r
	if err := fresh.initialize(ctx, c); err != nil {
		return err
	}
	return fresh.CheckEpoch(r.Epoch)
}
