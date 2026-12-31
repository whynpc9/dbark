//go:build dbarkfaults

package capture

import "os"

// Process tests stop after the durable rename, before the table marker.
func exportCheckpoint(heap bool) {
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
