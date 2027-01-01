// Package baseline is a disposable fixture, never linked into the CLI.
package baseline

import (
	"encoding/hex"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
)

const (
	rowCount   = 8192
	chunkRows  = 128
	acceptance = "independent_full_readback+chunk_receipts+enforced_unique_and_check"
)

// Reverse the order in the second pair. Each trial gets a new destination
// table, but all four reads share the same read-only source transaction.
var strategies = []struct {
	name  string
	batch int
}{
	{"prepared_row", 1}, {"prepared_multirow", 32},
	{"prepared_multirow", 32}, {"prepared_row", 1},
}

type measurement struct {
	Elapsed       time.Duration `json:"elapsed_ns"`
	Bytes         int64         `json:"bytes"`
	RowsPerSecond float64       `json:"rows_per_second"`
	MiBPerSecond  float64       `json:"mib_per_second"`
}

type percentiles struct {
	Samples int           `json:"samples"`
	P50     time.Duration `json:"p50_ns"`
	P95     time.Duration `json:"p95_ns"`
	P99     time.Duration `json:"p99_ns"`
}

type trial struct {
	Strategy  string                 `json:"strategy"`
	Batch     int                    `json:"rows_per_statement"`
	Stages    map[string]measurement `json:"stages"`
	Commits   percentiles            `json:"commit_latency"`
	PeakRSS   int64                  `json:"process_peak_rss_bytes"`
	PeakDisk  int64                  `json:"peak_spool_bytes"`
	LogGrowth int64                  `json:"tenant_log_growth_bytes"`
	Retries   int                    `json:"retries"`
	Verified  string                 `json:"verified_sha256"`
}

type report struct {
	Version      int       `json:"format_version"`
	Measured     time.Time `json:"measured_at"`
	Platform     string    `json:"platform"`
	Go           string    `json:"toolchain"`
	Source       string    `json:"postgresql_server_version_num"`
	Target       string    `json:"oceanbase_mysql_version"`
	SourceDriver string    `json:"source_driver_sha256"`
	Driver       string    `json:"target_driver_sha256"`
	Rows         int       `json:"rows"`
	Chunk        int       `json:"rows_per_transaction"`
	Dataset      string    `json:"dataset_sha256"`
	Acceptance   string    `json:"acceptance"`
	Trials       []trial   `json:"trials"`
}

func throughput(rows int, bytes int64, elapsed time.Duration) measurement {
	return measurement{elapsed, bytes, float64(rows) / elapsed.Seconds(), float64(bytes) / (1 << 20) / elapsed.Seconds()}
}

func latency(samples []time.Duration) percentiles {
	slices.Sort(samples)
	at := func(p int) time.Duration { return samples[(p*len(samples)+99)/100-1] }
	return percentiles{len(samples), at(50), at(95), at(99)}
}

func TestMetrics(t *testing.T) {
	if got := throughput(240, 10<<20, 2*time.Second); got.RowsPerSecond != 120 || got.MiBPerSecond != 5 {
		t.Fatal(got)
	}
	var ds []time.Duration
	for i := 100; i > 0; i-- {
		ds = append(ds, time.Duration(i))
	}
	if got := latency(ds); got != (percentiles{100, 50, 95, 99}) {
		t.Fatal(got)
	}
	if got := latency([]time.Duration{4, 1, 3}); got != (percentiles{3, 3, 4, 4}) {
		t.Fatal(got)
	}
}

func TestPublishedComparison(t *testing.T) {
	data, err := os.ReadFile("../../../evidence/performance/baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	var r report
	if err = artifact.Decode(data, &r); err != nil {
		t.Fatal(err)
	}
	src, _ := source.Driver(source.Postgres)
	hash, err := hex.DecodeString(r.Dataset)
	if r.Version != 1 || r.Measured.IsZero() || r.Source != "170006" || r.Target != "5.7.25-OceanBase_CE-v4.3.5.6" ||
		r.Platform != "linux/amd64" || r.Go != "go1.27.4" || r.SourceDriver != src.SHA256 || r.Driver != profile.OceanBaseDriver.SHA256 ||
		err != nil || len(hash) != 32 || r.Rows != rowCount || r.Chunk != chunkRows || len(r.Trials) != len(strategies) || r.Acceptance != acceptance {
		t.Fatal("incomplete comparison or changed scope")
	}
	stages := []string{"source_read", "canonical", "network", "target_write", "commit", "index", "constraint", "spool", "full_verify"}
	for i, a := range r.Trials {
		if a.Strategy != strategies[i].name || a.Batch != strategies[i].batch || a.Verified != r.Dataset ||
			len(a.Stages) != len(stages) || a.PeakRSS <= 0 || a.PeakDisk <= 0 || a.LogGrowth <= 0 || a.Retries != 0 || a.PeakDisk != a.Stages["spool"].Bytes {
			t.Fatal("unverified trial", i)
		}
		c := a.Commits
		if c.Samples != r.Rows/r.Chunk || c.P50 <= 0 || c.P50 > c.P95 || c.P95 > c.P99 || c.P99 > a.Stages["commit"].Elapsed {
			t.Fatal("invalid commit percentiles")
		}
		for _, k := range stages {
			s := a.Stages[k]
			if s.Elapsed <= 0 || s.Bytes <= 0 || s != throughput(r.Rows, s.Bytes, s.Elapsed) {
				t.Fatal("missing or inconsistent stage", k)
			}
			if k != "network" && k != "spool" && s.Bytes != r.Trials[0].Stages["canonical"].Bytes {
				t.Fatal("different logical input", k)
			}
		}
	}
}
