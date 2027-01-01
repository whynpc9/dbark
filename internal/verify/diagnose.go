package verify

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"slices"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/value"
)

// These are report limits, never comparison limits. All differing buckets
// remain in the primary evidence even if some row details cannot be retained.
const (
	maxGroups     = 128
	maxValueBytes = 512 << 10
)

type RowDifference struct {
	Fingerprint string `json:"key_fingerprint"`
	Kind        string `json:"kind"`
	Columns     []int  `json:"column_ordinals,omitempty"`
	SourceRows  int64  `json:"source_rows"`
	TargetRows  int64  `json:"target_rows"`
}

type diagnostics struct {
	key                []byte
	authorized         bool
	groups, valueBytes int
	values             []DiagnosticValues
}

type refinement struct {
	diagnostics
	o    plan.Entry
	enc  value.Encoder
	t    Table
	bits int
}

func (r *refinement) bucket(row []any) (*Difference, error) {
	if row == nil {
		return nil, nil
	}
	hash, err := r.enc.RowHash(row)
	if err != nil {
		return nil, err
	}
	id := multiset.BucketID(hash, r.bits)
	i, ok := slices.BinarySearchFunc(r.t.Differences, id, func(d Difference, k int) int { return cmp.Compare(*d.ID, k) })
	if !ok {
		return nil, nil
	}
	return &r.t.Differences[i], nil
}

// Attach a change to both of its affected buckets. The stable fingerprint
// correlates them without revealing either the key or an unkeyed row hash.
func (r *refinement) record(key []byte, row RowDifference, a, b *Difference, left, right []byte) {
	if r.groups >= maxGroups {
		r.t.Truncated = true
		return
	}
	r.groups++
	mac := hmac.New(sha256.New, r.key)
	mac.Write([]byte("diagnosis\x00" + r.t.ID + "\x00" + r.t.Diagnosis + "\x00"))
	mac.Write(key)
	row.Fingerprint = hex.EncodeToString(mac.Sum(nil))
	if a != nil {
		a.Rows = append(a.Rows, row)
	}
	if b != nil && a != b {
		b.Rows = append(b.Rows, row)
	}
	if !r.authorized {
		return
	}
	if len(left)+len(right) > maxValueBytes-r.valueBytes {
		r.t.Truncated = true
		return
	}
	r.valueBytes += len(left) + len(right)
	r.values = append(r.values, DiagnosticValues{r.t.ID, row.Fingerprint, left, right})
}

func (r *refinement) keyed(index int, left, right []any) error {
	a, err := r.bucket(left)
	if err != nil {
		return err
	}
	b, err := r.bucket(right)
	if err != nil || a == nil && b == nil {
		return err
	}
	var row RowDifference
	var key int64
	if left != nil {
		key = left[index].(int64)
		row.SourceRows = 1
	}
	if right != nil {
		key = right[index].(int64)
		row.TargetRows = 1
	}
	switch {
	case left == nil:
		row.Kind = "extra_target"
	case right == nil:
		row.Kind = "missing_target"
	default:
		columns, err := r.enc.Differences(left, right)
		if err != nil || len(columns) == 0 {
			return err
		}
		row.Kind = "changed"
		for _, i := range columns {
			row.Columns = append(row.Columns, r.o.Columns[i].Ordinal)
		}
	}
	var x, y []byte
	if r.authorized && r.groups < maxGroups {
		if left != nil {
			x, err = r.enc.Encode(left)
			if err != nil {
				return err
			}
		}
		if right != nil {
			y, err = r.enc.Encode(right)
			if err != nil {
				return err
			}
		}
	}
	r.record(binary.BigEndian.AppendUint64(nil, uint64(key)), row, a, b, x, y)
	return nil
}

// Stage rows until both rereads finish and reproduce the first comparison.
// A failed diagnostic pass cannot hide the mismatch or publish partial pairs.
func (d *diagnostics) refine(ctx context.Context, root *os.Root, src *capture.Reader, dst Target, o plan.Entry, sealed capture.Table, enc value.Encoder, t *Table, selection *sample) (int64, error) {
	if d.groups >= maxGroups {
		t.Truncated = true
		return 0, nil
	}
	bits := src.Plan.Verification.BucketBits
	r := refinement{diagnostics: *d, o: o, enc: enc, t: *t, bits: bits}
	r.t.Differences = slices.Clone(t.Differences)
	var peak int64
	measure := func(scan multiset.Scan) error {
		count, err := dst.Count(ctx, o)
		if err != nil {
			return err
		}
		right, err := measureTarget(ctx, root, src.Limits, bits, enc, count, scan, selection)
		peak = max(peak, right.Peak)
		if err != nil {
			return err
		}
		if right.Evidence != *t.Target || right.Scanned != right.ExactCount {
			return target.ErrIncomplete
		}
		return nil
	}
	// validate has already checked every adjacent sealed range from -inf
	// through +inf. Require the independent unfiltered scan to reproduce
	// those exact ranges and the target to have a live primary key.
	if pk, ok := o.OrderedIntegerKey(); ok && t.TargetShape.Constraints && t.CaptureMatched && t.Source.Scanned == sealed.Rows && t.Source.ExactCount == sealed.Rows {
		r.t.Diagnosis = "integer_primary_key"
		source := func(visit func([]any) error) error {
			same, err := src.FullScan(ctx, o, sealed, visit)
			if err != nil {
				return err
			}
			if !same {
				return target.ErrIncomplete
			}
			return nil
		}
		err := measure(func(add func([]any) error) error {
			ordered := func(visit func([]any) error) error {
				return dst.ScanByKey(ctx, o, src.TargetRows(o, func(row []any) error {
					if err := add(row); err != nil {
						return err
					}
					return visit(row)
				}))
			}
			return mergeByKey(pk, source, ordered, func(a, b []any) error { return r.keyed(pk, a, b) })
		})
		if err != nil {
			return peak, err
		}
	} else {
		r.t.Diagnosis = "canonical_row"
		err := r.unordered(func(source, destination func([]any) error) error {
			left, same, err := src.MeasureSourceRows(ctx, root, enc, o, sealed, source)
			peak = max(peak, left.Peak)
			if err != nil {
				return err
			}
			if selection != nil {
				left, _ = selection.project(left)
			}
			if same != t.CaptureMatched || left.Evidence != *t.Source || left.Scanned != left.ExactCount {
				return target.ErrIncomplete
			}
			return measure(func(add func([]any) error) error {
				return dst.Scan(ctx, o, src.TargetRows(o, func(row []any) error {
					if err := add(row); err != nil {
						return err
					}
					return destination(row)
				}))
			})
		})
		if err != nil {
			return peak, err
		}
	}
	*d, *t = r.diagnostics, r.t
	return peak, nil
}

// Count complete canonical rows in each failed bucket, keeping NULLs,
// trailing spaces and duplicates distinct regardless of database order.
func (r *refinement) whole(g *group) {
	if g.source == g.target {
		return
	}
	row := RowDifference{Kind: "multiplicity", SourceRows: g.source, TargetRows: g.target}
	data := []byte(g.row)
	left, right := data, data
	if g.source == 0 {
		row.Kind = "extra_target"
		left = nil
	}
	if g.target == 0 {
		row.Kind = "missing_target"
		right = nil
	}
	r.record(data, row, g.bucket, nil, left, right)
}
