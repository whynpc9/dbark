package capture

import (
	"context"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

// ViewProof contains no rows and lives only inside the encrypted capture.
// The digest is over the entire canonical multiset, including duplicates.
type ViewProof struct {
	ID     string `json:"view_id"`
	Rows   int64  `json:"rows"`
	Digest string `json:"digest"`
}

func (m Manifest) validViews(p plan.Plan) bool {
	if p.Verification.Views == "compiled" {
		return len(m.Views) == 0
	}
	if len(m.Views) != len(p.ViewOrder) {
		return false
	}
	for i, v := range m.Views {
		if v.ID != p.ViewOrder[i] || v.Rows < 0 || !isHex(v.Digest, 64) {
			return false
		}
	}
	return true
}

func (r *Reader) captureViews(ctx context.Context, m *Manifest) error {
	if r.Plan.Verification.Views == "compiled" {
		return nil
	}
	for _, o := range r.Plan.Views() {
		full, err := r.whole(ctx, preflightRows, o, Table{}, nil, nil)
		if err != nil {
			return err
		}
		if full.Scanned != full.ExactCount {
			return target.ErrIncomplete
		}
		m.Views = append(m.Views, ViewProof{ID: o.StableID, Rows: full.Scanned, Digest: full.Digest})
	}
	return nil
}

// CheckView compares a new live read with the sealed source. A complete
// offline package already carries the independent view read, never a query
// evaluated against the target or reconstructed from the exported tables.
func (r *Reader) CheckView(ctx context.Context, o plan.Entry, proof ViewProof) (bool, int64, error) {
	if proof.ID != o.StableID || o.Conversion == nil {
		return false, 0, artifact.ErrInvalid
	}
	if r.offline() {
		return true, 0, ctx.Err()
	}
	full, err := r.whole(ctx, compareRows, o, Table{Rows: proof.Rows}, nil, nil)
	if err != nil {
		return false, full.Peak, err
	}
	if full.ExactCount != proof.Rows || full.Scanned != proof.Rows || full.Digest != proof.Digest {
		return false, full.Peak, r.recordBreak()
	}
	return true, full.Peak, nil
}
