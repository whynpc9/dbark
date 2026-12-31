package verify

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

type bucket struct {
	count  int64
	digest value.Hash
}

type summary struct {
	Evidence
	buckets []bucket
	peak    int64
}

func number(h hash.Hash, n int64) {
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(n)))
}

func digest(ctx context.Context, s *sorter, schema value.Hash, bits int) (summary, error) {
	if bits < 1 || bits > 16 {
		return summary{}, artifact.ErrInvalid
	}
	result := summary{buckets: make([]bucket, 1<<bits)}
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
		b := &result.buckets[id]
		part.Sum(b.digest[:0])
		number(table, int64(id))
		number(table, b.count)
		table.Write(b.digest[:])
		id++
		if id < len(result.buckets) {
			part = start("dbark-bucket-v1")
			number(part, int64(id))
		}
	}
	err := s.sorted(ctx, func(row value.Hash) error {
		target := int(binary.BigEndian.Uint16(row[:2]) >> (16 - bits))
		if target < id {
			return artifact.ErrInvalid
		}
		for id < target {
			finish()
		}
		number(part, sha256.Size)
		part.Write(row[:])
		result.buckets[id].count++
		result.Scanned++
		return nil
	})
	if err != nil {
		return summary{}, err
	}
	for id < len(result.buckets) {
		finish()
	}
	result.Digest = hex.EncodeToString(table.Sum(nil))
	result.peak = s.peak
	return result, ctx.Err()
}

type scan func(func([]any) error) error

func measure(ctx context.Context, root *os.Root, limits config.Limits, bits int, enc value.Encoder, count int64, read scan) (out summary, err error) {
	if count < 0 || bits < 1 || bits > 16 {
		return summary{}, artifact.ErrInvalid
	}
	// Keep both sides' bucket summaries and reserve space for the merge
	// cursors, output page, ciphertext and a single decoded row.
	available := limits.MemoryBudgetBytes - (128 << bits) - (128 << 10)
	pageRows := int(min(1<<15, available/(8*sha256.Size)))
	s, err := newSorter(root, pageRows, limits.TempDiskBudgetBytes)
	if err != nil {
		return summary{}, err
	}
	defer func() {
		out.peak = s.peak
		err = errors.Join(err, s.close())
	}()
	if err = read(func(row []any) error {
		h, err := enc.RowHash(row)
		if err != nil {
			return err
		}
		return s.add(ctx, h)
	}); err != nil {
		return summary{}, err
	}
	out, err = digest(ctx, s, enc.Schema, bits)
	out.ExactCount = count
	return out, err
}
