//go:build dbarkfaults

package capture

import (
	"fmt"
	"os"
)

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
