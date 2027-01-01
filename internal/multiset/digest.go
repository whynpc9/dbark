package multiset

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"os"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/value"
)

// ExactCount comes from its own COUNT statement. Scanned counts only
// canonical rows accepted through a normal end of the full-table stream.
type Evidence struct {
	ExactCount int64  `json:"exact_count"`
	Scanned    int64  `json:"scanned_rows"`
	Digest     string `json:"table_digest"`
}

type Bucket struct {
	Count  int64
	Digest value.Hash
}

type Summary struct {
	Evidence
	Buckets []Bucket
	Peak    int64
}

// BucketID is shared by full comparison, rehearsals and failure diagnosis.
func BucketID(row value.Hash, bits int) int {
	return int(binary.BigEndian.Uint16(row[:2]) >> (16 - bits))
}

func number(h hash.Hash, n int64) {
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(n)))
}

func digest(ctx context.Context, s *sorter, schema value.Hash, bits int) (Summary, error) {
	if bits < 1 || bits > 16 {
		return Summary{}, artifact.ErrInvalid
	}
	result := Summary{Buckets: make([]Bucket, 1<<bits)}
	start := func(prefix string) hash.Hash {
		h := sha256.New()
		h.Write([]byte(prefix))
		h.Write(schema[:])
		h.Write([]byte{byte(bits)})
		return h
	}
	table := start("dbark-table-v1")
	id := 0
	part := start("dbark-bucket-v1")
	number(part, 0)
	// Include every bucket, even when the entire table is empty.
	finish := func() {
		b := &result.Buckets[id]
		part.Sum(b.Digest[:0])
		number(table, int64(id))
		number(table, b.Count)
		table.Write(b.Digest[:])
		id++
		if id < len(result.Buckets) {
			part = start("dbark-bucket-v1")
			number(part, int64(id))
		}
	}
	err := s.sorted(ctx, func(row value.Hash) error {
		target := BucketID(row, bits)
		if target < id {
			return artifact.ErrInvalid
		}
		for id < target {
			finish()
		}
		number(part, sha256.Size)
		part.Write(row[:])
		result.Buckets[id].Count++
		result.Scanned++
		return nil
	})
	if err != nil {
		return Summary{}, err
	}
	for id < len(result.Buckets) {
		finish()
	}
	result.Digest = hex.EncodeToString(table.Sum(nil))
	result.Peak = s.peak
	return result, ctx.Err()
}

type Scan func(func([]any) error) error

const maxPageRows = 1 << 15

func sortOverhead(bits int) int64 { return (128 << bits) + (128 << 10) }

// Reservation includes both bucket summaries and all merge buffers. Only
// one sort is active at once, even during generation transfer and readback.
func Reservation(limits config.Limits, bits int) (int64, error) {
	if bits < 1 || bits > 16 {
		return 0, artifact.ErrInvalid
	}
	memory := limits.MemoryBudgetBytes
	if limits.SortMemoryBytes > 0 {
		memory = min(memory, limits.SortMemoryBytes)
	}
	base := sortOverhead(bits)
	if memory < base+8*sha256.Size {
		return 0, ErrBudget
	}
	return min(memory, base+maxPageRows*8*sha256.Size), nil
}

func Measure(ctx context.Context, root *os.Root, limits config.Limits, bits int, enc value.Encoder, count int64, read Scan) (out Summary, err error) {
	if count < 0 || bits < 1 || bits > 16 {
		return Summary{}, artifact.ErrInvalid
	}
	// Keep both sides' bucket summaries and reserve space for the merge
	// cursors, output page, ciphertext and a single decoded row.
	memory, err := Reservation(limits, bits)
	if err != nil {
		return Summary{}, err
	}
	pageRows := int((memory - sortOverhead(bits)) / (8 * sha256.Size))
	s, err := newSorter(root, pageRows, limits.TempDiskBudgetBytes)
	if err != nil {
		return Summary{}, err
	}
	defer func() {
		out.Peak = s.peak
		err = errors.Join(err, s.close())
	}()
	if err = read(func(row []any) error {
		h, err := enc.RowHash(row)
		if err != nil {
			return err
		}
		return s.add(ctx, h)
	}); err != nil {
		return Summary{}, err
	}
	out, err = digest(ctx, s, enc.Schema, bits)
	out.ExactCount = count
	return out, err
}
