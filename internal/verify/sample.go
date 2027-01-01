package verify

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/value"
)

// Sampling never changes capture, publication or the independent source
// proof. Choose one residue of the approved content buckets, starting at
// the first occupied source bucket so even a small nonempty table contributes.
type sample int

func selectSample(source multiset.Summary) sample {
	for i, b := range source.Buckets {
		if b.Count > 0 {
			return sample(i % 16)
		}
	}
	return 0
}

func (s sample) includes(id int) bool { return id%16 == int(s) }

type Sample struct {
	Method     string `json:"method"`
	SourceRows int64  `json:"source_rows"`
	TargetRows int64  `json:"target_rows"`
}

// project consumes the full summary after its source proof is checked.
// Bucket digests bind the schema, bit width, bucket ID and multiplicity.
// Keep a separate domain so a sample can never stand in for full evidence.
func (s sample) project(m multiset.Summary) (multiset.Summary, int64) {
	h := sha256.New()
	h.Write([]byte("dbark-sampled-buckets-v1"))
	var n int64
	for id, b := range m.Buckets {
		if !s.includes(id) {
			m.Buckets[id] = multiset.Bucket{}
			continue
		}
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(b.Count)))
		h.Write(b.Digest[:])
		n += b.Count
	}
	m.Digest = hex.EncodeToString(h.Sum(nil))
	return m, n
}

// The target cursor must still reach normal EOF and agree with its own
// exact count. Only selected rows are sent to the external sorter.
func measureTarget(ctx context.Context, root *os.Root, l config.Limits, bits int, enc value.Encoder, count int64, scan multiset.Scan, selection *sample) (multiset.Summary, error) {
	if selection == nil {
		return multiset.Measure(ctx, root, l, bits, enc, count, scan)
	}
	var scanned int64
	out, err := multiset.Measure(ctx, root, l, bits, enc, count, func(add func([]any) error) error {
		return scan(func(row []any) error {
			hash, err := enc.RowHash(row)
			if err != nil {
				return err
			}
			scanned++
			if !selection.includes(multiset.BucketID(hash, bits)) {
				return ctx.Err()
			}
			return add(row)
		})
	})
	if err == nil {
		out, _ = selection.project(out)
		out.Scanned = scanned
	}
	return out, err
}
