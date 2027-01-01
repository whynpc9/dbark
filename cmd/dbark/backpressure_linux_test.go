//go:build (dm8 || kingbasees || oceanbase) && linux

package main_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/testkit"
)

// These routes pin the first 4,096-row transaction under a 32 KiB batch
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

// The native assertions are specific to each database. The admitted
// work, fault boundary, resource budget and progress criteria are shared.
func (m *migration) pressure(t *testing.T, cross bool, fault testkit.Binary, relay *faultproxy.Proxy, progress func(string) string, rows func() string) {
	t.Helper()
	const budget = 96 << 20
	m.yaml = strings.Replace(m.yaml, "chunk_target_rows: 2, workers: 1, batch_rows: 1", fmt.Sprintf("chunk_target_rows: 4096, chunk_max_bytes: 33554432, workers: 2, batch_rows: 64, batch_bytes: 32768, memory_budget_bytes: %d", budget), 1)
	if cross {
		m.crossApprove(t, m.crossInspect(t))
	} else {
		m.pgInspectAll(t)
		m.plan = m.pgPlan(t, "approved", 0)
	}
	sealed := m.capture(t, "capture.json", 0)
	if len(sealed.Tables) != 1 || sealed.Tables[0].Rows != 16384 || len(sealed.Tables[0].Chunks) != 4 {
		t.Fatal("byte limit changed transaction boundaries")
	}
	for _, tight := range []string{
		strings.Replace(m.yaml, "batch_bytes: 32768", "batch_bytes: 7168", 1),
		strings.Replace(m.yaml, fmt.Sprint(budget), "33554432", 1),
	} {
		writeFile(t, m.file("migration.yaml"), []byte(tight))
		m.cli(t, 3, m.applyArgs("refused")...)
		if _, err := os.Stat(m.file("refused")); !os.IsNotExist(err) {
			t.Fatal("loaded despite inadequate local budget")
		}
	}
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	c := interruptedChunk{migration: m, chunk: sealed.Tables[0].Chunks[0].ID}
	p := c.pauseChunk(t, ctx, fault, "slow_append", relay)
	if r := p.before.Resources; r == nil || r.MemoryBytes != budget || r.ReservedBytes > budget || r.PrefetchBytes == 0 || p.before.Workers != 2 {
		t.Fatal("missing admission control", r)
	}
	until := time.Now().Add(150 * time.Second)
	for {
		got := progress(c.chunk)
		if got == "3|12288|0" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("second worker did not progress independently", got)
		}
		time.Sleep(200 * time.Millisecond)
	}
	m.checkBackpressure(t, p, budget)
	run, err := load.Read(m.file("run"))
	if err != nil || run.CompletedChunks != 4 || run.LoadedRows != 16384 || rows() != "16384" {
		t.Fatal("missing full-width rows", err)
	}
	m.planForResume(t)
	m.verify(t, 0)
}
