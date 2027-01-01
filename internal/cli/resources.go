package cli

import (
	"fmt"
	"io"
	"runtime/debug"
	"runtime/metrics"
	"time"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/target"
)

// The CLI owns one invocation. Leave a quarter of the process budget for
// non-Go memory, fragmentation and headroom. Preserve a tighter GOMEMLIMIT.
// GC pacing supplements the hard admission checks in the reader.
func measureResources(l config.Limits, log io.Writer) func() {
	previous := debug.SetMemoryLimit(-1)
	soft := l.MemoryBudgetBytes - l.MemoryBudgetBytes/4
	if soft < previous {
		debug.SetMemoryLimit(soft)
	}
	stop, done := make(chan struct{}), make(chan uint64)
	go func() {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		samples := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		var peak uint64
		for {
			metrics.Read(samples)
			peak = max(peak, samples[0].Value.Uint64())
			select {
			case <-tick.C:
			case <-stop:
				done <- peak
				return
			}
		}
	}()
	return func() {
		close(stop)
		peak := <-done
		debug.SetMemoryLimit(previous)
		fmt.Fprintf(log, "resources sampled_heap_peak_bytes=%d peak_rss_bytes=%d\n", peak, target.PeakRSS())
	}
}
