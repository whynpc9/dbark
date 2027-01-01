package verify

import (
	"iter"

	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/target"
)

// The queries are unbounded and both order by the same numeric key. Check
// monotonicity even for rows outside the failed buckets. Pulling only the
// source keeps at most one row from each cursor and no detached workers.
func mergeByKey(index int, source, destination multiset.Scan, compare func([]any, []any) error) error {
	ordered := func(scan multiset.Scan) multiset.Scan {
		return func(visit func([]any) error) error {
			var last int64
			seen := false
			return scan(func(row []any) error {
				if index < 0 || index >= len(row) {
					return target.ErrIncomplete
				}
				k, ok := row[index].(int64)
				if !ok || seen && k <= last {
					return target.ErrIncomplete
				}
				last, seen = k, true
				return visit(row)
			})
		}
	}

	var readErr error
	next, stop := iter.Pull(func(yield func([]any) bool) {
		readErr = ordered(source)(func(row []any) error {
			if !yield(row) {
				return target.ErrIncomplete
			}
			return nil
		})
	})
	defer stop()
	left, more := next()
	if readErr != nil {
		return readErr
	}
	err := ordered(destination)(func(right []any) error {
		k := right[index].(int64)
		for more && left[index].(int64) < k {
			if err := compare(left, nil); err != nil {
				return err
			}
			left, more = next()
			if readErr != nil {
				return readErr
			}
		}
		if !more || k < left[index].(int64) {
			return compare(nil, right)
		}
		if err := compare(left, right); err != nil {
			return err
		}
		left, more = next()
		return readErr
	})
	if err != nil {
		return err
	}
	for more {
		if err := compare(left, nil); err != nil {
			return err
		}
		left, more = next()
	}
	return readErr
}
