package capture

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

// The ordered transfer digest checks that a claimed range still matches
// capture. Independent full content verification has a separate contract.
type digest struct {
	h    hash.Hash
	rows int64
}

func newDigest(table string) digest {
	h := sha256.New()
	h.Write([]byte("dbark-transfer-v1\x00" + table))
	return digest{h: h}
}

func (d *digest) add(row Row) error {
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	d.h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(data))))
	d.h.Write(data)
	d.rows++
	return nil
}

func (d digest) sum() string { return hex.EncodeToString(d.h.Sum(nil)) }

type partition struct {
	table    Table
	target   int64
	previous int64
	digest   digest
	budget   *int
}

func (b *partition) finish(upper *int64) error {
	if *b.budget <= 0 {
		return ErrLimit
	}
	*b.budget--
	n := len(b.table.Chunks)
	c := Chunk{Through: upper, Rows: b.digest.rows, Digest: b.digest.sum()}
	if n > 0 {
		c.After = b.table.Chunks[n-1].Through
	}
	id, err := chunkID(b.table.ID, n, c)
	if err != nil {
		return err
	}
	c.ID = id
	b.table.Chunks = append(b.table.Chunks, c)
	b.table.Rows += c.Rows
	b.digest = newDigest(b.table.ID)
	return nil
}

func (b *partition) visit(key int64, row Row, _ int64) error {
	if b.digest.rows > 0 && key <= b.previous {
		return ErrValue
	}
	if b.digest.rows == b.target {
		// Defer sealing until another row arrives. An exact multiple
		// therefore ends with a real open-ended range, never an empty tail.
		last := b.previous
		if err := b.finish(&last); err != nil {
			return err
		}
	}
	b.previous = key
	for i := range b.table.Preflight {
		b.table.Preflight[i].Checked++
		if row[i] != nil {
			b.table.Preflight[i].NonNull++
		}
	}
	return b.digest.add(row)
}

func (r *Reader) Capture(ctx context.Context) (Manifest, error) {
	m := Manifest{FormatVersion: FormatVersion, Encoding: EncodingFor(r.Plan.Rules), PlanHash: r.Plan.PlanHash, Epoch: r.Epoch}
	budget := maxFile / 256
	for _, o := range r.Plan.Objects {
		b := partition{table: Table{ID: o.StableID}, target: int64(r.Plan.Chunking.TargetRows), digest: newDigest(o.StableID), budget: &budget}
		for _, col := range o.Mappings {
			b.table.Preflight = append(b.table.Preflight, Domain{Column: col.Column, Decision: "exact", Narrowing: col.Narrowing})
		}
		if err := r.Scan(ctx, o, Chunk{}, b.visit); err != nil {
			return Manifest{}, err
		}
		// Empty tables also produce one (-inf,+inf) read and a receipt.
		if err := b.finish(nil); err != nil {
			return Manifest{}, err
		}
		m.Tables = append(m.Tables, b.table)
	}
	if err := r.CheckFreeze(); err != nil {
		return Manifest{}, err
	}
	return m, m.Validate(r.Plan)
}

// Transfer is called only by WriteClaimed after the unique claim succeeds.
// A mismatch, cancellation or non-EOF error rolls back the entire chunk.
func (r *Reader) Transfer(ctx context.Context, o plan.Entry, c Chunk, write target.Writer[Row]) (target.Draft, error) {
	d := newDigest(o.StableID)
	limit := min(r.Limits.BatchBytes, r.Limits.MemoryBudgetBytes/int64(r.Limits.Workers))
	var batch []Row
	var used int64
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := write(batch...); err != nil {
			return err
		}
		clear(batch)
		batch = batch[:0]
		used = 0
		return nil
	}
	err := r.Scan(ctx, o, c, func(_ int64, row Row, size int64) error {
		if d.rows >= c.Rows {
			return artifact.ErrInvalid
		}
		// Charge the owned slice and interfaces even for all-NULL values.
		charge := size + int64(32+32*len(row))
		if charge > limit {
			return ErrLimit
		}
		if len(batch) >= r.Limits.BatchRows || charge > limit-used {
			if err := flush(); err != nil {
				return err
			}
		}
		if err := d.add(row); err != nil {
			return err
		}
		batch = append(batch, row)
		used += charge
		return nil
	})
	if err != nil {
		return target.Draft{}, err
	}
	if d.rows != c.Rows || d.sum() != c.Digest {
		return target.Draft{}, artifact.ErrInvalid
	}
	if err := flush(); err != nil {
		return target.Draft{}, err
	}
	if err := r.CheckFreeze(); err != nil {
		return target.Draft{}, err
	}
	return target.Draft{Rows: d.rows, Digest: c.Digest, EOF: true}, nil
}
