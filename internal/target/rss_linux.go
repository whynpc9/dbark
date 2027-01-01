//go:build linux

package target

import (
	"os"
	"strconv"
	"strings"
)

// PeakRSS uses the high-water mark for this address space. getrusage
// can include memory inherited from a large launcher before exec.
func PeakRSS() int64 {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	return peakFromStatus(string(status))
}

func peakFromStatus(status string) int64 {
	for line := range strings.Lines(status) {
		if rest, found := strings.CutPrefix(line, "VmHWM:"); found {
			fields := strings.Fields(rest)
			if len(fields) != 2 || fields[1] != "kB" {
				return 0
			}
			kib, err := strconv.ParseUint(fields[0], 10, 63-10)
			if err != nil {
				return 0
			}
			return int64(kib) * 1024
		}
	}
	return 0
}
