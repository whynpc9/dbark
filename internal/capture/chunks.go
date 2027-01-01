package capture

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/operation"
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

// Before the last row the ordered stream must still have room for the
// inclusive upper key. At the last row the digest is already conclusive.
func (d digest) matchesPrefix(key int64, want Chunk) bool {
	if d.rows < want.Rows {
		return want.Through == nil || key < *want.Through
	}
	return d.rows == want.Rows && (want.Through == nil || key == *want.Through) && d.sum() == want.Digest
}

type partition struct {
	table    Table
	target   int64
	previous int64
	digest   digest
	budget   *int
}

// Reserve half the metadata allowance for keyed ranges. Charge both
// digest strings, the key bounds and slice capacity for each descriptor.
const chunkBytes = 256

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

func (b *partition) visit(key int64, row decoded) error {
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
	return b.digest.add(row.original)
}

func (r *Reader) Capture(ctx context.Context) (Manifest, error) {
	m, err := r.initial(ctx)
	if err != nil {
		return Manifest{}, err
	}
	return m, m.Validate(r.Plan)
}

func (r *Reader) initial(ctx context.Context) (Manifest, error) {
	read, report := operation.RowCounter(ctx)
	defer report()
	m := Manifest{FormatVersion: versionFor(r.Plan), Encoding: EncodingFor(r.Plan.Rules), PlanHash: r.Plan.PlanHash, Epoch: r.Epoch}
	gens, tables := r.Plan.Generators(), r.Plan.Tables()
	m.Tables = make([]Table, 0, len(tables))
	columns := m.bindGenerators(gens, tables)
	budget := int(min(maxFile, metadataBytes(r.Limits)/2) / chunkBytes)
	for _, o := range tables {
		b := partition{table: Table{ID: o.StableID}, target: int64(r.Plan.Chunking.TargetRows), digest: newDigest(o.StableID), budget: &budget}
		b.table.Preflight = domains(o)
		if m.FormatVersion >= budgetVersion {
			b.table.Sizes = &Sizes{}
		}
		bound := columns[o.StableID]
		meter := r.transactions(o, true)
		observe := func(row decoded) error {
			read()
			if err := meter.add(row); err != nil {
				return err
			}
			if sizes := b.table.Sizes; sizes != nil {
				sizes.ValueBytes = max(sizes.ValueBytes, row.largest)
				sizes.RowBytes = max(sizes.RowBytes, row.size)
			}
			for _, c := range bound {
				if err := m.Generators[c.index].observe(row.projected[c.field]); err != nil {
					return err
				}
			}
			return nil
		}
		if o.Direct != nil || o.Spool {
			full, err := r.whole(ctx, preflightRows, o, b.table, b.table.Preflight, observe)
			if err != nil {
				return Manifest{}, err
			}
			if full.ExactCount != full.Scanned {
				return Manifest{}, target.ErrIncomplete
			}
			if o.Spool {
				b.table.SpoolDigest = full.Digest
			} else {
				b.table.Whole = &Whole{Strategy: o.Direct.Strategy, Digest: full.Digest}
			}
			b.table.Rows = full.Scanned
			m.Tables = append(m.Tables, b.table)
			continue
		}
		// A cursor can end cleanly after losing the last open-ended range.
		// Its own partition totals cannot establish table coverage.
		count, err := r.Count(ctx, o)
		if err != nil {
			return Manifest{}, err
		}
		evidence := scanEvidence{preflightRows, b.table.Preflight, nil}
		if err := r.scan(ctx, o, Chunk{}, evidence, func(key int64, row decoded) error {
			if err := observe(row); err != nil {
				return err
			}
			return b.visit(key, row)
		}); err != nil {
			return Manifest{}, err
		}
		// Empty tables also produce one (-inf,+inf) read and a receipt.
		if err := b.finish(nil); err != nil {
			return Manifest{}, err
		}
		if b.table.Rows != count {
			return Manifest{}, target.ErrIncomplete
		}
		m.Tables = append(m.Tables, b.table)
	}
	if err := r.captureViews(ctx, &m); err != nil {
		return Manifest{}, err
	}
	for i, o := range gens {
		next, ok := continuation(*o.Counter, m.Epoch.Positions[i], m.Generators[i].Maximum)
		if !ok {
			return Manifest{}, &PreflightError{o.StableID, o.Counter.Column, "generator_range", ErrValue}
		}
		m.Generators[i].Next = next
	}
	if err := r.CheckGenerators(ctx); err != nil {
		return Manifest{}, err
	}
	if err := r.CheckSource(ctx); err != nil {
		return Manifest{}, err
	}
	return m, m.validate(r.Plan, true)
}

// Both block export and load check a live range before handing each row
// to a writer. Workers may retry, so count each range independently
// against the table bounds. Archived blocks have their own checks.
func (r *Reader) transferScan(ctx context.Context, o plan.Entry, t Table, c Chunk, visit func(decoded) error) error {
	if o.Spool || r.offline() {
		if r.archive == nil || c.ID == "" {
			return artifact.ErrInvalid
		}
		return r.archive.scan(ctx, r, o, c, nil, func(_ int64, row decoded) error { return visit(row) })
	}
	d := newDigest(o.StableID)
	meter := r.transactions(o, false)
	evidence := scanEvidence{transferRows, domains(o), t.Preflight}
	err := r.scan(ctx, o, c, evidence, func(key int64, row decoded) error {
		if err := d.add(row.original); err != nil {
			return err
		}
		if !d.matchesPrefix(key, c) {
			return r.invalidate(artifact.ErrInvalid)
		}
		if err := meter.add(row); err != nil {
			return err
		}
		return visit(row)
	})
	// Only normal EOF can establish a short or empty range.
	if err == nil && (d.rows != c.Rows || d.rows == 0 && d.sum() != c.Digest) {
		return r.invalidate(artifact.ErrInvalid)
	}
	return err
}

// Transfer is called only by WriteClaimed after the unique claim succeeds.
// A mismatch, cancellation or non-EOF error rolls back the entire chunk.
func (r *Reader) Transfer(ctx context.Context, o plan.Entry, t Table, c Chunk, write target.Writer[Row]) (target.Draft, error) {
	if t.ID != o.StableID {
		return target.Draft{}, artifact.ErrInvalid
	}
	read, report := operation.RowCounter(ctx)
	defer report()
	limit := r.Limits.BatchBytes
	maxRows := o.BatchRows(r.Limits.BatchRows, r.Profile)
	if maxRows < 1 {
		return target.Draft{}, ErrLimit
	}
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
	err := r.transferScan(ctx, o, t, c, func(row decoded) error {
		read()
		charge := row.charge()
		if len(batch) >= maxRows || charge > limit-used {
			if err := flush(); err != nil {
				return err
			}
		}
		batch = append(batch, row.projected)
		used += charge
		return nil
	})
	if err != nil {
		return target.Draft{}, err
	}
	if err := flush(); err != nil {
		return target.Draft{}, err
	}
	if err := r.CheckFreeze(); err != nil {
		return target.Draft{}, err
	}
	return target.Draft{Rows: c.Rows, Digest: c.Digest, EOF: true}, nil
}
