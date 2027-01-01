//go:build dbarkfaults

package capture

import (
	"fmt"
	"io"
	"os"

	"github.com/whynpc9/dbark/internal/source"
)

// Simulate a cursor that loses its tail without an error, or reports a
// transport failure at the very end, after the final row was delivered.
type faultyRows struct {
	source.Rows
	remaining int
}

func (r *faultyRows) Next() bool {
	if r.remaining == 0 {
		return false
	}
	if r.remaining > 0 {
		r.remaining--
	}
	return r.Rows.Next()
}

func (r *faultyRows) Err() error {
	if r.remaining < 0 {
		return io.ErrUnexpectedEOF
	}
	return r.Rows.Err()
}

func scanCheckpoint(rows source.Rows, purpose scanPurpose, bounds Chunk) source.Rows {
	point := os.Getenv("DBARK_TEST_POINT")
	if purpose == preflightRows && point == "capture_short_cursor" {
		return &faultyRows{rows, 4}
	}
	if purpose == transferRows && bounds.After != nil && bounds.Through == nil {
		switch point {
		case "transfer_omit_tail":
			return &faultyRows{rows, 0}
		case "transfer_abnormal_eof":
			return &faultyRows{rows, -1}
		}
	}
	return rows
}

func pauseCheckpoint(point string) {
	if os.Getenv("DBARK_TEST_POINT") != point {
		return
	}
	fmt.Fprintln(os.Stderr, "DBARK_PAUSED", point)
	var b [1]byte
	if n, _ := os.Stdin.Read(b[:]); n != 1 || b[0] != 'g' {
		os.Exit(99)
	}
}

func discoveryCheckpoint() { pauseCheckpoint("before_discovery") }

// Process tests stop after the durable rename, before the table marker.
func exportCheckpoint(heap bool) {
	if heap {
		pauseCheckpoint("wait_after_heap_block")
	}
	point := os.Getenv("DBARK_TEST_POINT")
	if heap && point == "after_heap_block" || !heap && point == "after_keyed_block" {
		os.Exit(99)
	}
}

func sealCheckpoint() {
	if os.Getenv("DBARK_TEST_POINT") == "after_package_seal" {
		os.Exit(99)
	}
}
