package capture

import (
	"errors"
	"math"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/failure"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

func TestTransactionAccounting(t *testing.T) {
	row := decoded{size: 8, projected: Row{int64(7)}}
	r := Reader{Limits: config.Limits{BatchBytes: 72, ChunkMaxBytes: 144}}
	r.Plan.Chunking.TargetRows = 2
	o := plan.Entry{}
	meter := r.transactions(o, true)
	for range 5 {
		if err := meter.add(row); err != nil {
			t.Fatal(err)
		}
	}
	meter = r.transactions(o, false)
	if meter.add(row) != nil || meter.add(row) != nil || !errors.Is(meter.add(row), ErrChunkLimit) {
		t.Fatal("split a sealed chunk")
	}
	r.Limits.ChunkMaxBytes = 143
	o.Spool = true
	meter = r.transactions(o, true)
	if meter.add(row) != nil || !errors.Is(meter.add(row), ErrChunkLimit) {
		t.Fatal("flush reset the heap block budget")
	}
	o.Spool = false
	o.Direct = &plan.Direct{}
	meter = r.transactions(o, false)
	if meter.add(row) != nil || meter.add(row) != nil {
		t.Fatal("generation transactions share a budget")
	}
	r.Limits.ChunkMaxBytes = 71
	meter = r.transactions(o, false)
	if !errors.Is(meter.add(row), ErrChunkLimit) {
		t.Fatal("impossible generation transaction")
	}
}

func TestGlobalAdmission(t *testing.T) {
	cfg, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	report, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	r := Reader{Limits: cfg.Limits, Profile: report}
	r.Plan.Verification = cfg.Verification
	o := plan.Entry{Object: catalog.Object{Kind: "table", Structure: catalog.Structure{Columns: []catalog.Column{{Ordinal: 1, Type: "int"}}}}, Decision: plan.Auto}
	r.Plan.Objects = []plan.Entry{o}
	r.Limits.MemoryBudgetBytes = 128 << 20
	r.Limits.Workers = 2
	if err := r.admit(); err != nil {
		t.Fatal(err)
	}
	small := r.Resources
	if small.PrefetchBytes < 65536 || small.SortBytes <= 0 || small.ReservedBytes > r.Limits.MemoryBudgetBytes {
		t.Fatal(small)
	}
	// The active reader must reserve even for NULLs. Neither a small batch
	// nor tiny local value caps bound a whole-value driver before Scan.
	r.Limits.BatchBytes = 128
	r.Limits.MaxValueBytes = 1
	for i := range 80 {
		o.Columns = append(o.Columns, catalog.Column{Ordinal: i + 2, Type: "varchar", MaxBytes: 8000, Nullable: true})
	}
	r.Plan.Objects[0] = o
	if !errors.Is(r.admit(), ErrMemory) {
		t.Fatal("ignored the declared prefetch envelope")
	}
	r.Plan.Objects[0].Columns = o.Columns[:2]
	r.Limits.MaxValueBytes = cfg.Limits.MaxValueBytes
	r.Limits.Workers = 1
	r.Limits.BatchBytes = 16 << 20
	if err := r.admit(); err != nil || r.Resources.PrefetchBytes <= small.PrefetchBytes {
		t.Fatal(err, r.Resources)
	}
	r.Limits.Workers = 6
	if !errors.Is(r.admit(), ErrMemory) {
		t.Fatal("each worker received the full process budget")
	}
	r.Limits.BatchBytes = math.MaxInt64
	r.Limits.MemoryBudgetBytes = math.MaxInt64
	if !errors.Is(r.admit(), ErrMemory) {
		t.Fatal("worker accounting overflow")
	}
	r.Limits = cfg.Limits
	r.Limits.Workers = math.MaxInt
	if err := r.admit(); err != nil || r.Limits.Workers != 7 {
		t.Fatal("controller connection not reserved", r.Limits, err)
	}
	r.Plan.Objects[0].Columns[1].MaxBytes = -1
	if r.admit() == nil {
		t.Fatal("whole-value allocation with no finite bound")
	}
}

func TestOfflineEpochMemoryOverrun(t *testing.T) {
	// An authenticated archive needs no source connection. An observed
	// overrun while checking it must be distinguishable from corruption.
	r := Reader{archive: &archiveReader{}, Resources: Resources{MemoryBytes: 1}}
	if err := r.CheckEpoch(r.Epoch); !errors.Is(err, ErrMemory) || failure.Classify(err) != failure.Resource {
		t.Fatal("missed process limit", err)
	}
	if err := r.CheckEpoch(Epoch{SourceIdentity: "different"}); failure.Classify(err) != failure.Integrity {
		t.Fatal("lost integrity classification", err)
	}
}

func TestWriteLimitsFromSealedRows(t *testing.T) {
	p, m := sample(t, []int64{1, 2}, 2)
	p.FormatVersion = plan.FormatVersion
	p.Chunking.MaxBytes = 300
	o := &p.Objects[0]
	o.Kind = "table"
	o.Columns = []catalog.Column{{Ordinal: 1, Type: "int"}, {Ordinal: 3, Type: "binary", MaxBytes: 10}}
	r := Reader{Plan: p, Limits: config.Limits{MaxRowBytes: 18, MaxValueBytes: 10, BatchBytes: 114, ChunkMaxBytes: 300}}
	m.FormatVersion = FormatVersion
	table := &m.Tables[0]
	if m.Validate(p) == nil {
		t.Fatal("accepted missing size evidence")
	}
	table.Sizes = &Sizes{RowBytes: 18, ValueBytes: 10}
	if err := m.Validate(p); err != nil {
		t.Fatal(err)
	}
	if err := r.CheckWriteLimits(m); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []*int64{&r.Limits.MaxRowBytes, &r.Limits.MaxValueBytes, &r.Limits.BatchBytes} {
		*limit--
		if err := r.CheckWriteLimits(m); !errors.Is(err, ErrLimit) {
			t.Fatal("admitted tighter write limits", err)
		}
		*limit++
	}
	table.Sizes.ValueBytes = 19
	if m.Validate(p) == nil {
		t.Fatal("value larger than all rows")
	}
	p.FormatVersion = plan.PackageVersion
	m.FormatVersion = 4
	if m.Validate(p) == nil {
		t.Fatal("accepted a v5 field on v4")
	}
	table.Sizes = nil
	if err := m.Validate(p); err != nil {
		t.Fatal(err)
	}
}

func TestTargetReadbackBudget(t *testing.T) {
	r := Reader{Limits: config.Limits{MaxValueBytes: 4, MaxRowBytes: 6}}
	o := plan.Entry{Object: catalog.Object{StableID: "t", Structure: catalog.Structure{Columns: []catalog.Column{{Ordinal: 1}, {Ordinal: 2}}}}}
	n := 0
	visit := r.TargetRows(o, func([]any) error { n++; return nil })
	for _, row := range [][]any{{"12345", nil}, {"1234", []byte{1, 2, 3}}, {nil, int64(3)}} {
		if err := visit(row); !errors.Is(err, ErrLimit) {
			t.Fatal(err)
		}
	}
	if err := visit([]any{"中", []byte{1, 2, 3}}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
