//go:build kingbasees || oceanbase

// Package receipts validates committed facts for targets using sealed
// chunks and immutable generation 1, including table-spooled heaps.
// Session, DDL, transaction and routing checks belong to each adapter.
package receipts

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

type Reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// SQL fragments here are constants or adapter-quoted control names.
type Tables struct {
	Select, Chunks, Publications, Generations string
}

func each(ctx context.Context, q Reader, stmt string, visit func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, stmt)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return err
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

const Fields = `chunk_id,descriptor,run_id,table_id,generation_no,physical_id,row_qty,data_digest,completed,
 claim_pid=final_pid AND claim_xid=final_xid AND claim_pid>0 AND claim_xid>0`

type Chunk struct {
	target.Receipt
	generation load.Generation
	run        string
}

func (r *Chunk) Scan(row interface{ Scan(...any) error }) error {
	var same bool
	g := &r.generation
	if err := row.Scan(&r.ID, &r.Descriptor, &r.run, &g.TableID, &g.Number, &g.PhysicalID, &r.Rows, &r.Digest, &r.EOF, &same); err != nil {
		return err
	}
	if !same || !r.EOF || r.Rows < 0 || len(r.Digest) != 64 {
		return target.ErrReceipt
	}
	return nil
}

func (r Chunk) Matches(run string, w load.Work) bool {
	return r.run == run && r.generation == w.Generation && r.Key == w.Key && r.Digest == w.Chunk.Digest && r.Rows == w.Chunk.Rows
}

func (m Tables) eachPublication(ctx context.Context, q Reader, visit func(load.Generation, string, string, int, int64) error) error {
	return each(ctx, q, m.Select+"table_id,run_id,generation_no,physical_id,table_hash,chunk_qty,row_qty FROM "+m.Publications, func(rows *sql.Rows) error {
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
func (m Tables) Check(ctx context.Context, q Reader, b load.Binding, p plan.Plan, sealed capture.Manifest, status string) (load.Ledger, int64, error) {
	out := load.Ledger{Status: status, Completed: map[string]bool{}, Published: map[string]bool{}}
	entries := p.Tables()
	if len(entries) != len(sealed.Tables) || len(b.Tables) != len(sealed.Tables) {
		return out, 0, artifact.ErrInvalid
	}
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
	err = each(ctx, q, m.Select+Fields+" FROM "+m.Chunks, func(rows *sql.Rows) error {
		var r Chunk
		if err := r.Scan(rows); err != nil {
			return err
		}
		pos, ok := expected[r.ID]
		if !ok || out.Completed[r.ID] {
			return target.ErrReceipt
		}
		i := pos.table
		w, err := b.Identity.Work(entries[i], b.Tables[i], sealed.Tables[i].Chunks[pos.chunk])
		if err != nil || !r.Matches(b.RunID, w) {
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

func (m Tables) GenerationsMatch(ctx context.Context, q Reader, run string, sealed capture.Manifest, gens []load.Generation) error {
	if len(gens) != len(sealed.Tables) {
		return artifact.ErrInvalid
	}
	tables := map[string]int{}
	for i, g := range gens {
		tables[g.TableID] = i
	}
	err := each(ctx, q, m.Select+"table_id,run_id,physical_id,generation_no,table_hash FROM "+m.Generations, func(rows *sql.Rows) error {
		var g load.Generation
		var id, digest string
		if err := rows.Scan(&g.TableID, &id, &g.PhysicalID, &g.Number, &digest); err != nil {
			return err
		}
		i, ok := tables[g.TableID]
		if !ok || id != run || g != gens[i] || g.TableID != sealed.Tables[i].ID {
			return artifact.ErrInvalid
		}
		want, err := artifact.Hash(sealed.Tables[i])
		if err != nil || digest != want {
			return artifact.ErrInvalid
		}
		delete(tables, g.TableID)
		return nil
	})
	if err != nil || len(tables) != 0 {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return nil
}

func (m Tables) Progress(ctx context.Context, tx Reader, b load.Binding, status string) (load.Progress, error) {
	p := load.Progress{Status: status}
	var err error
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
	err = each(ctx, tx, m.Select+"table_id,generation_no,physical_id,run_id,table_hash FROM "+m.Generations, func(rows *sql.Rows) error {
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
	err = each(ctx, tx, m.Select+Fields+" FROM "+m.Chunks, func(rows *sql.Rows) error {
		var r Chunk
		if err := r.Scan(rows); err != nil {
			return err
		}
		o := expected[r.generation.TableID]
		if o == nil || p.Status == "PREPARING" {
			return target.ErrReceipt
		}
		w, err := b.Identity.Work(plan.Entry{}, o.g, capture.Chunk{ID: r.ID, Rows: r.Rows, Digest: r.Digest})
		if err != nil || !r.Matches(b.RunID, w) {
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
	return p, nil
}
