//go:build kingbasees

package kingbase

import (
	"context"
	"database/sql"
	"errors"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

func (m *migration) eachPublication(ctx context.Context, q reader, visit func(load.Generation, string, string, int, int64) error) error {
	return each(ctx, q, "SELECT table_id,run_id,generation_no,physical_id,table_hash,chunk_qty,row_qty FROM "+m.table(publications), func(rows *sql.Rows) error {
		var g load.Generation
		var run, digest string
		var n int
		var count int64
		if err := rows.Scan(&g.TableID, &run, &g.Number, &g.PhysicalID, &digest, &n, &count); err != nil {
			return err
		}
		return visit(g, run, digest, n, count)
	})
}

// A single attempt schedules tables serially. Only the first unpublished
// table can have committed chunks. A later receipt would prove that the
// ledger no longer describes an execution of the approved schedule.
func (m *migration) ledger(ctx context.Context, q reader, b load.Binding, p plan.Plan, sealed capture.Manifest, status string) (load.Ledger, int64, error) {
	out := load.Ledger{Status: status, Completed: map[string]bool{}, Published: map[string]bool{}}
	entries := p.Tables()
	type position struct{ table, chunk int }
	tables := map[string]int{}
	expected := map[string]position{}
	for i, t := range sealed.Tables {
		tables[t.ID] = i
		for j, c := range t.Chunks {
			expected[c.ID] = position{i, j}
		}
	}
	err := m.eachPublication(ctx, q, func(g load.Generation, run, digest string, n int, count int64) error {
		i, ok := tables[g.TableID]
		if !ok || out.Published[g.TableID] || run != b.RunID || b.Tables[i] != g {
			return target.ErrReceipt
		}
		t := sealed.Tables[i]
		want, err := artifact.Hash(t)
		if err != nil || digest != want || count != t.Rows || n != len(t.Chunks) {
			return target.ErrReceipt
		}
		out.Published[t.ID] = true
		return nil
	})
	if err != nil {
		return out, 0, err
	}
	var total int64
	err = each(ctx, q, "SELECT "+receiptFields+" FROM "+m.table(chunks), func(rows *sql.Rows) error {
		var r receipt
		if err := r.scan(rows); err != nil {
			return err
		}
		pos, ok := expected[r.ID]
		if !ok || out.Completed[r.ID] {
			return target.ErrReceipt
		}
		i := pos.table
		w, err := b.Identity.Work(entries[i], b.Tables[i], sealed.Tables[i].Chunks[pos.chunk])
		if err != nil || !r.matches(b.RunID, w) {
			return target.ErrReceipt
		}
		out.Completed[r.ID] = true
		total += r.Rows
		return nil
	})
	if err != nil {
		return out, 0, err
	}
	if status == "PREPARING" && (len(out.Completed) > 0 || len(out.Published) > 0) {
		return out, 0, target.ErrReceipt
	}
	pending := false
	for _, t := range sealed.Tables {
		published := out.Published[t.ID]
		if published && pending || !published && status != "LOADING" && status != "PREPARING" {
			return out, 0, target.ErrReceipt
		}
		for _, c := range t.Chunks {
			if published && !out.Completed[c.ID] || pending && out.Completed[c.ID] {
				return out, 0, target.ErrReceipt
			}
		}
		pending = !published
	}
	return out, total, nil
}

func (m *migration) InspectLoad(ctx context.Context, _ string, b *load.Binding, p plan.Plan, sealed capture.Manifest, freeze func() error) (load.Ledger, error) {
	var empty load.Ledger
	if err := m.Check(ctx); err != nil {
		return empty, err
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	_, status, err := m.bound(ctx, tx, *b, p, sealed)
	if err != nil {
		return empty, err
	}
	if status != "PREPARING" && status != "LOADING" && status != "DATA_LOADED" {
		return empty, artifact.ErrInvalid
	}
	ledger, _, err := m.ledger(ctx, tx, *b, p, sealed, status)
	if err != nil {
		return empty, err
	}
	if err := freeze(); err != nil {
		return empty, err
	}
	if status == "PREPARING" {
		if err := m.barrier(ctx, tx); err != nil {
			return empty, err
		}
		if err := m.change(ctx, tx, *b, status, "LOADING"); err != nil {
			return empty, err
		}
		ledger.Status = "LOADING"
	}
	if err := m.commit(tx); err != nil {
		return empty, err
	}
	m.binding, m.plan, m.sealed = *b, p, sealed
	return ledger, nil
}

func (m *migration) CompleteTable(ctx context.Context, g load.Generation, t capture.Table) error {
	beforeTableReceipt()
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := m.barrier(ctx, tx); err != nil {
		return err
	}
	b := m.binding
	_, status, err := m.bound(ctx, tx, b, m.plan, m.sealed)
	if err != nil || status != "LOADING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	digest, err := artifact.Hash(t)
	if err != nil {
		return err
	}
	err = one(tx.ExecContext(ctx, "INSERT INTO "+m.table(publications)+" VALUES ($1,$2,$3,$4,$5,$6,$7)",
		t.ID, b.RunID, g.Number, g.PhysicalID, digest, len(t.Chunks), t.Rows))
	if err != nil {
		return err
	}
	// Validate the prospective publication, including empty tables, inside
	// its transaction. No local number of successful sends authorizes it.
	if _, _, err := m.ledger(ctx, tx, b, m.plan, m.sealed, status); err != nil {
		return err
	}
	beforeTableCommit()
	return m.commit(tx)
}

func (m *migration) Loaded(ctx context.Context, tables, completed int, rows int64) error {
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := m.barrier(ctx, tx); err != nil {
		return err
	}
	b := m.binding
	_, status, err := m.bound(ctx, tx, b, m.plan, m.sealed)
	if err != nil || status != "LOADING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	ledger, total, err := m.ledger(ctx, tx, b, m.plan, m.sealed, "DATA_LOADED")
	if err != nil || len(ledger.Published) != tables || len(ledger.Completed) != completed || total != rows {
		return errors.Join(target.ErrReceipt, err)
	}
	if b.Rules == plan.KingbaseStructureRules {
		if err := m.createMembers(ctx, tx, m.plan, true, nil); err != nil {
			return err
		}
		s, hash, err := m.catalog(ctx, tx, b.Rules)
		if err != nil || hash != b.ControlHash || !s.finalized(m.plan, m.sealed) {
			return errors.Join(artifact.ErrInvalid, err)
		}
		final, err := s.finalHash()
		if err != nil {
			return err
		}
		if err := one(tx.ExecContext(ctx, "UPDATE "+m.table(jobs)+" SET final_hash=$1 WHERE run_id=$2 AND final_hash=''", final, b.RunID)); err != nil {
			return err
		}
	}
	if err := m.change(ctx, tx, b, status, "DATA_LOADED"); err != nil {
		return err
	}
	return m.commit(tx)
}

// Status uses one read-only snapshot and never acquires a controller lock.
// Resume and verify additionally validate every descriptor against capture.
func (m *migration) Progress(ctx context.Context, _ string, b load.Binding) (load.Progress, error) {
	var p load.Progress
	if !m.accepts(b.Identity) {
		return p, artifact.ErrInvalid
	}
	tx, err := m.control.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	s, hash, err := m.catalog(ctx, tx, b.Rules)
	if err != nil {
		return p, err
	}
	if !b.Preparing && (hash != b.ControlHash || s.tableCount() != len(controls)+len(b.Tables)) {
		return p, artifact.ErrInvalid
	}
	p.Status, err = m.job(ctx, tx, b.Identity, hash, s)
	if err != nil {
		return p, err
	}
	if err := m.checkSteps(ctx, tx, b.RunID, s, nil); err != nil {
		return p, err
	}
	if b.Preparing {
		if p.Status != "PREPARING" {
			return p, artifact.ErrInvalid
		}
		return p, m.control.clean()
	}
	type observed struct {
		g         load.Generation
		hash      string
		chunks    int
		rows      int64
		published bool
	}
	expected := map[string]*observed{}
	for _, g := range b.Tables {
		expected[g.TableID] = &observed{g: g}
	}
	err = each(ctx, tx, "SELECT table_id,generation_no,physical_id,run_id,table_hash FROM "+m.table(generations), func(rows *sql.Rows) error {
		var run, hash string
		var g load.Generation
		if err := rows.Scan(&g.TableID, &g.Number, &g.PhysicalID, &run, &hash); err != nil {
			return err
		}
		o := expected[g.TableID]
		if run != b.RunID || o == nil || g != o.g || g.PhysicalID <= 0 || len(hash) != 64 || o.hash != "" {
			return artifact.ErrInvalid
		}
		o.hash = hash
		return nil
	})
	if err != nil {
		return p, err
	}
	err = each(ctx, tx, "SELECT "+receiptFields+" FROM "+m.table(chunks), func(rows *sql.Rows) error {
		var r receipt
		if err := r.scan(rows); err != nil {
			return err
		}
		o := expected[r.generation.TableID]
		if o == nil || p.Status == "PREPARING" {
			return target.ErrReceipt
		}
		w, err := b.Identity.Work(plan.Entry{}, o.g, capture.Chunk{ID: r.ID, Rows: r.Rows, Digest: r.Digest})
		if err != nil || !r.matches(b.RunID, w) {
			return target.ErrReceipt
		}
		o.chunks++
		o.rows += r.Rows
		return nil
	})
	if err != nil {
		return p, err
	}
	err = m.eachPublication(ctx, tx, func(g load.Generation, run, digest string, n int, count int64) error {
		o := expected[g.TableID]
		if o == nil || run != b.RunID || g != o.g || digest != o.hash || n <= 0 || n != o.chunks || count != o.rows {
			return target.ErrReceipt
		}
		o.published = true
		return nil
	})
	if err != nil {
		return p, err
	}
	pending := false
	for _, g := range b.Tables {
		o := expected[g.TableID]
		if o.hash == "" || pending && o.chunks != 0 || !o.published && p.Status != "LOADING" && p.Status != "PREPARING" {
			return p, target.ErrReceipt
		}
		pending = !o.published
		p.CompletedChunks += o.chunks
		p.LoadedRows += o.rows
	}
	return p, m.control.clean()
}

// All foreign keys are validated together with the DATA_LOADED transition.
func (m *migration) Finalize(ctx context.Context, _ plan.Entry, _ load.Generation, _ bool, freeze func() error) error {
	if err := freeze(); err != nil {
		return err
	}
	return m.Check(ctx)
}
func (m *migration) FinalizeViews(ctx context.Context, p plan.Plan, freeze func() error) error {
	if err := freeze(); err != nil {
		return err
	}
	// The final views were already compiled inside the DDL transaction.
	// Re-read their definitions, result columns and dependencies after load.
	_, status, err := m.bound(ctx, m.control, m.binding, p, m.sealed)
	if err != nil || status != "LOADING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return m.Check(ctx)
}
func (*migration) BeginWhole(context.Context, string, plan.Plan, capture.Manifest, plan.Entry, load.Generation, func() error) (plan.Entry, load.Generation, error) {
	return plan.Entry{}, load.Generation{}, artifact.ErrInvalid
}
func (*migration) CompleteWhole(context.Context, load.Generation, capture.Table, load.Batches) error {
	return artifact.ErrInvalid
}
func (*migration) PublishWhole(context.Context, plan.Entry, load.Generation, capture.Table, load.Batches, func() error, func(plan.Entry) error) error {
	return artifact.ErrInvalid
}
