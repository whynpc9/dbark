//go:build (dm8 || kingbasees) && linux

package main_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// Both routes pin the first 4,096-row transaction under a 32 KiB batch
// cap. Measure the child before releasing it, then check every append.
func (m *migration) checkBackpressure(t *testing.T, p pausedChunk, budget int64) {
	t.Helper()
	// Independently observe the child's high-water mark under pressure.
	// wait4's Maxrss can include the test runner's memory before exec.
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", p.cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	var pausedKiB int64
	for line := range strings.Lines(string(status)) {
		if strings.HasPrefix(line, "VmHWM:") {
			if _, err := fmt.Sscanf(line, "VmHWM: %d kB", &pausedKiB); err != nil {
				t.Fatal(err)
			}
		}
	}
	paused := pausedKiB * 1024
	if paused <= 0 || paused > budget {
		t.Fatalf("child RSS under backpressure = %d", paused)
	}
	if _, err := p.stdin.Write([]byte("g")); err != nil {
		t.Fatal(err)
	}
	p.stdin.Close()
	var batches int
	var heap, rss int64
	for p.scan.Scan() {
		line := p.scan.Text()
		m.safe(t, line)
		if strings.HasPrefix(line, "DBARK_BATCH ") {
			if line != "DBARK_BATCH 4" {
				t.Fatal("unexpected append size", line)
			}
			batches++
		}
		if strings.HasPrefix(line, "resources ") {
			if _, err := fmt.Sscanf(line, "resources sampled_heap_peak_bytes=%d peak_rss_bytes=%d", &heap, &rss); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := p.scan.Err(); err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	m.safe(t, p.out.String())
	t.Logf("rows=16384 bytes=%d batch_calls_in_one_chunk=%d memory_budget=%d reserved=%d sampled_heap_peak=%d reported_rss=%d paused_rss=%d", 16384*7168, batches, budget, p.before.Resources.ReservedBytes, heap, rss, paused)
	if batches != 1024 || heap <= 0 || heap > budget || rss <= 0 || rss > budget {
		t.Fatal("unexpected delivery or resource use")
	}
}
