//go:build linux

package target

import "testing"

func TestPeakFromStatus(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   int64
	}{
		{"Name:\tdbark\nVmHWM:\t    8240 kB\nVmRSS:\t 2000 kB\n", 8240 * 1024},
		{"VmHWM: 1234 kB", 1234 * 1024},
		{"VmRSS: 8192 kB\n", 0},
		{"VmHWM: 1024 MB\n", 0},
		{"VmHWM: -1 kB\n", 0},
		{"VmHWM: 9223372036854775807 kB\n", 0},
		{"VmHWM: bad kB\n", 0},
	} {
		if got := peakFromStatus(tc.status); got != tc.want {
			t.Errorf("peak from %q = %d, want %d", tc.status, got, tc.want)
		}
	}
}
