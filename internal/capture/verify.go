package capture

import (
	"context"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/source"
)

// Count is independent of range discovery, transfer receipts and row iteration.
func (r *Reader) Count(ctx context.Context, o plan.Entry) (int64, error) {
	if r.offline() {
		t, ok := r.archive.tables[o.StableID]
		if !ok {
			return 0, artifact.ErrInvalid
		}
		return t.Proof.ExactCount, nil
	}
	conn, err := r.pin(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	var n int64
	if o.Kind == "view" && !plan.IsKingbase(r.Plan.Rules) {
		rows, err := source.ViewRows(ctx, conn, "SELECT COUNT_BIG(*) FROM "+o.Qualified())
		if err != nil {
			return 0, r.sourceError(ctx, err)
		}
		defer rows.Close()
		if !rows.Next() {
			if rows.Err() != nil {
				return 0, r.sourceError(ctx, rows.Err())
			}
			return 0, ErrValue
		}
		if err := rows.Scan(&n); err != nil {
			return 0, r.sourceError(ctx, err)
		}
		if rows.Next() {
			return 0, ErrValue
		}
		return n, r.sourceError(ctx, rows.Err())
	}
	ctx, check := source.CheckMessages(ctx)
	query := "SELECT COUNT_BIG(*) FROM " + o.Qualified()
	if plan.IsKingbase(r.Plan.Rules) {
		query = "SELECT COUNT(*) FROM ONLY " + o.PostgresName()
	}
	err = conn.QueryRowContext(ctx, query).Scan(&n)
	if err != nil {
		return 0, r.sourceError(ctx, err)
	}
	return n, check()
}

// A successful independent count can disprove continuity even if the
// subsequent scan or external sort fails. Only the initial scan has no
// sealed count to compare against.
func (r *Reader) checkedCount(ctx context.Context, purpose scanPurpose, o plan.Entry, expected int64) (int64, error) {
	n, err := r.Count(ctx, o)
	if err != nil || purpose == preflightRows || n == expected {
		return n, err
	}
	return n, r.contentDrift(purpose)
}

// FullScan never uses capture ranges as predicates. The caller gets every
// row for its independent content comparison. As a separate freeze check,
// reconstruct the transfer digests from that same complete, ordered stream.
func (r *Reader) FullScan(ctx context.Context, o plan.Entry, sealed Table, visit func([]any) error) (bool, error) {
	i := 0
	d := newDigest(o.StableID)
	same := true
	observed := domains(o)
	evidence := scanEvidence{compareRows, observed, sealed.Preflight}
	err := r.scan(ctx, o, Chunk{}, evidence, func(key int64, row decoded) error {
		if !same {
			return visit(row.projected)
		}
		if i >= len(sealed.Chunks) || sealed.Rows == 0 {
			same = false
		} else {
			if err := d.add(row.original); err != nil {
				return err
			}
			want := sealed.Chunks[i]
			same = d.matchesPrefix(key, want)
			if d.rows == want.Rows {
				i++
				d = newDigest(o.StableID)
			}
		}
		// Persist the first mismatch before the visitor can fail or the
		// next read can disconnect. Keep streaming for the failure report.
		if !same {
			if err := r.recordBreak(); err != nil {
				return err
			}
		}
		return visit(row.projected)
	})
	if err != nil || !same {
		return false, err
	}
	// A short stream is evidence only at normal EOF. Record it before
	// returning control to the sorter's final merge.
	same = i == len(sealed.Chunks) && d.rows == 0
	if sealed.Rows == 0 {
		same = len(sealed.Chunks) == 1 && d.sum() == sealed.Chunks[0].Digest
	}
	if !same || !slices.Equal(observed, sealed.Preflight) {
		return false, r.recordBreak()
	}
	return true, nil
}

// Recheck the epoch, source identity and approved schema after verification.
func (r *Reader) Recheck(ctx context.Context, c config.Config) error {
	if err := r.recheckArchive(ctx); err != nil || r.offline() {
		return err
	}
	fresh := *r
	if err := fresh.initialize(ctx, c); err != nil {
		return r.sourceError(ctx, err)
	}
	return r.sourceError(ctx, fresh.CheckEpoch(r.Epoch))
}
