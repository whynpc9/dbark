package capture

import (
	"fmt"
	"runtime/metrics"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/spool"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/value"
)

// Count owned interfaces and slice headers even for all-NULL rows. Both
// batch and transaction limits use this charge, not compressed file size.
func (row decoded) charge() int64 {
	return row.size + ownedOverhead(len(row.projected))
}

func ownedOverhead(columns int) int64 { return 32 + 32*int64(columns) }

// Sizes is encrypted with the capture. Both figures are payload lengths,
// independent of worker configuration, scan order and batch boundaries.
type Sizes struct {
	ValueBytes int64 `json:"largest_value_bytes"`
	RowBytes   int64 `json:"largest_row_bytes"`
}

func (s Sizes) valid(rows int64, columns int, maxChunk int64) bool {
	if rows == 0 {
		return s == (Sizes{})
	}
	return maxChunk > 0 && s.ValueBytes >= 0 && s.ValueBytes <= s.RowBytes && (s.RowBytes == 0) == (s.ValueBytes == 0) &&
		s.RowBytes <= maxChunk-ownedOverhead(columns)
}

// CheckWriteLimits is called after authenticating the capture and before
// any DDL, claims or replacement generations. Old captures lack byte
// observations and retain the runtime checks on every row and transaction.
func (r *Reader) CheckWriteLimits(m Manifest) error {
	tables := r.Plan.Tables()
	if len(tables) != len(m.Tables) {
		return artifact.ErrInvalid
	}
	for i, t := range m.Tables {
		if t.Sizes == nil || t.Rows == 0 {
			continue
		}
		switch {
		case t.Sizes.ValueBytes > r.Limits.MaxValueBytes:
			return &PreflightError{t.ID, 0, "value_bytes", ErrLimit}
		case t.Sizes.RowBytes > r.Limits.MaxRowBytes:
			return &PreflightError{t.ID, 0, "row_bytes", ErrLimit}
		case t.Sizes.RowBytes > r.Limits.BatchBytes-ownedOverhead(len(tables[i].Columns)):
			return &PreflightError{t.ID, 0, "batch_bytes", ErrLimit}
		}
	}
	return nil
}

var ErrChunkLimit = fmt.Errorf("%w, chunk_max_bytes exceeded or changed. Replan and recapture with smaller chunks or an approved larger limit", ErrLimit)

// A meter belongs to a single scan, never to a worker or a batch. During
// initial capture and heap export the next range starts every TargetRows.
// A sealed range gets a fresh meter and can never be subdivided.
type transactionMeter struct {
	table              string
	maxBatch, maxChunk int64
	rows, resetAt      int
	used               int64
}

func (r *Reader) transactions(o plan.Entry, partition bool) transactionMeter {
	m := transactionMeter{table: o.StableID, maxBatch: r.Limits.BatchBytes, maxChunk: r.Limits.ChunkMaxBytes}
	if partition {
		m.resetAt = r.Plan.Chunking.TargetRows
	}
	if o.Direct != nil {
		// A generation has no sealed ranges. Each future batch is one
		// transaction, so preflight tests whether a single row can fit.
		m.resetAt = 1
	}
	return m
}

func (m *transactionMeter) add(row decoded) error {
	if m.resetAt > 0 && m.rows == m.resetAt {
		m.rows, m.used = 0, 0
	}
	n := row.charge()
	if n > m.maxChunk-m.used {
		return &PreflightError{m.table, 0, "chunk_max_bytes", ErrChunkLimit}
	}
	if n > m.maxBatch {
		return &PreflightError{m.table, 0, "batch_bytes", ErrLimit}
	}
	m.used += n
	m.rows++
	return nil
}

var ErrMemory = fmt.Errorf("%w, insufficient memory_budget_bytes for the selected workers, driver buffers, batches and sort", ErrLimit)

// Resources describes one attempt. It is diagnostic, never a source of
// authority when recovering a run. Prefetch and scratch are per worker.
type Resources struct {
	MemoryBytes   int64 `json:"memory_budget_bytes"`
	ReservedBytes int64 `json:"reserved_bytes"`
	MetadataBytes int64 `json:"metadata_bytes"`
	SortBytes     int64 `json:"sort_bytes"`
	PrefetchBytes int64 `json:"prefetch_bytes_per_worker"`
	ScratchBytes  int64 `json:"scratch_bytes_per_worker"`
	ChunkBytes    int64 `json:"chunk_max_bytes"`
	RowBytes      int64 `json:"max_row_bytes"`
	ValueBytes    int64 `json:"max_value_bytes"`
}

// Reserve separately for plan, chunk descriptors, package inventory, nonce
// audit and JSON. Never let a store size itself from the entire process cap.
func metadataBytes(l config.Limits) int64 { return min(256<<20, l.MemoryBudgetBytes/4) }

func spoolLimits(l config.Limits) spool.Limits {
	// Keep the original per-document limit. Only the inventory and nonce
	// audit use the smaller share that coexists with decoded indexes.
	metadata := metadataBytes(l)
	return spool.Limits{
		MaxJSONBytes:        min(maxFile, metadata),
		InventoryBytes:      metadata / 2,
		TempDiskBudgetBytes: l.TempDiskBudgetBytes,
	}
}

// The driver may have already materialized a complete row before Scan.
// A local value limit (or the size of the last row) cannot bound that
// allocation. Use the widest declaration on either side, with room for
// UTF-16 source projections, four-byte target characters and scalar casts.
func driverRow(o plan.Entry) (int64, error) {
	if len(o.Columns) == 0 || len(o.Columns) > 1024 {
		return 0, ErrMemory
	}
	if o.Columns[0].Postgres != nil {
		// The shared source/target projection bounds the entire row
		// before client delivery. Hex may expand the payload twofold.
		var projected int64
		for _, c := range o.Columns {
			switch c.Type {
			case "bytea":
				projected += 2 * spool.MaxFrame
			case "text", "json", "jsonb":
				projected += spool.MaxFrame
			case "character varying":
				if c.MaxBytes < 0 {
					projected += spool.MaxFrame
				} else {
					projected += int64(c.MaxBytes)
				}
			case "numeric":
				if precision, _ := plan.KingbaseNumeric(c); precision > 0 {
					projected += int64(precision + 3)
				} else {
					projected += 131072 + 16383 + 2
				}
			default:
				projected += 64
			}
		}
		return min(projected, 2*spool.MaxFrame) + int64(64*len(o.Columns)), nil
	}
	var width int64
	for _, c := range o.Columns {
		t, err := value.Describe(c)
		if err != nil {
			return 0, ErrMemory
		}
		n := int64(64)
		switch t.Kind {
		case "fixed_text", "text", "binary", "varbinary":
			if c.MaxBytes > 8000 {
				return 0, ErrMemory
			}
			n = int64(t.Width)
			if t.Kind == "fixed_text" || t.Kind == "text" {
				n *= 4
			} else if len(o.Mappings) > 0 && plan.IsKingbase(o.Mappings[0].Rules) {
				n *= 2 // native bytes on the source, hex on the target
			}
		}
		width += n + 64
	}
	return width, nil
}

// Admission precedes any business SELECT. Only one table and one sort are
// active, but all worker slots can be blocked in a synchronous Append with
// their own batch, an in-flight row, driver queues and encrypted buffers.
func (r *Reader) admit() error {
	l := &r.Limits
	connections := profile.DM8Connections
	if plan.IsKingbase(r.Plan.Rules) {
		connections = profile.KingbaseConnections
	} else if plan.IsOceanBase(r.Plan.Rules) {
		connections = profile.OceanBaseConnections
	}
	l.Workers = min(l.Workers, connections-1)
	if l.Workers <= 0 || l.BatchBytes <= 0 || l.MemoryBudgetBytes < 32<<20 {
		return ErrMemory
	}
	if !r.Profile.Tested("max_bind_parameters") || !r.Profile.Tested("max_statement_bytes") {
		return artifact.ErrInvalid
	}
	var widest int64
	for _, o := range append(r.Plan.Tables(), r.Plan.Views()...) {
		n, err := driverRow(o)
		if err != nil {
			return err
		}
		if o.Kind != "view" && o.BatchRows(l.BatchRows, r.Profile) < 1 {
			return &PreflightError{o.StableID, 0, "prepared_statement", ErrLimit}
		}
		widest = max(widest, n)
	}
	sort, err := multiset.Reservation(*l, r.Plan.Verification.BucketBits)
	if err != nil {
		return err
	}
	// go-mssqldb v1.12.0 queues five tokens plus producer and consumer.
	// DM8 v1.8.23 uses rowPrefetch=8 and fetch buffers up to 64 KiB.
	// Charge two copies for driver growth and transport buffers.
	prefetch := 2 * (7*widest + max(64<<10, 8*widest))
	if r.Plan.PostgresSource() && (plan.IsKingbase(r.Plan.Rules) || plan.IsOceanBase(r.Plan.Rules)) {
		// Both drivers stream rows. Reserve framing,
		// decoded row and driver scratch on both sides, including large rows.
		prefetch = 4 * max(256<<10, 4*widest)
	}
	// Connection, gzip and encrypted frame buffers, plus transient decoded,
	// transformed, bound and JSON-escaped values while the batch is full.
	scratch := int64(4<<20) + 16*widest
	metadata := metadataBytes(*l)
	base := (32 << 20) + metadata + sort // runtime, controller and shared state
	workers := int64(l.Workers)
	// Subtract and divide before multiplying user-controlled limits.
	if base > l.MemoryBudgetBytes || l.BatchBytes > (l.MemoryBudgetBytes-base)/workers-prefetch-scratch {
		return ErrMemory
	}
	r.Resources = Resources{MemoryBytes: l.MemoryBudgetBytes, ReservedBytes: base + workers*(l.BatchBytes+prefetch+scratch),
		MetadataBytes: metadata, SortBytes: sort, PrefetchBytes: prefetch, ScratchBytes: scratch,
		ChunkBytes: l.ChunkMaxBytes, RowBytes: l.MaxRowBytes, ValueBytes: l.MaxValueBytes}
	return r.checkMemory()
}

// A measured overrun is a resource failure, never evidence of source drift.
// The static reservation is also enforced on platforms without RSS metrics.
func (r *Reader) checkMemory() error {
	limit := r.Resources.MemoryBytes
	if limit <= 0 {
		return nil
	}
	if rss := target.PeakRSS(); rss > limit {
		return ErrMemory
	} else if rss == 0 {
		// Where no process high-water metric is available, still stop
		// on an observed Go heap overrun. Do not report this as RSS.
		samples := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		metrics.Read(samples)
		if samples[0].Value.Uint64() > uint64(limit) {
			return ErrMemory
		}
	}
	return nil
}

// TargetRows guards the independent readback without applying source
// transformations to stored values. The canonical encoder checks domains.
func (r *Reader) TargetRows(o plan.Entry, visit func([]any) error) func([]any) error {
	var rows uint64
	return func(row []any) error {
		if len(row) != len(o.Columns) {
			return ErrValue
		}
		if rows%128 == 0 {
			if err := r.checkMemory(); err != nil {
				return err
			}
		}
		rows++
		var total int64
		for i, v := range row {
			var n int64
			switch x := v.(type) {
			case nil:
			case int64, float64:
				n = 8
			case bool:
				n = 1
			case []byte:
				n = int64(len(x))
			case string:
				n = int64(len(x))
			case time.Time:
				n = 32
			default:
				return ErrValue
			}
			if n > r.Limits.MaxValueBytes {
				return &PreflightError{o.StableID, o.Columns[i].Ordinal, "value_bytes", ErrLimit}
			}
			total += n
		}
		if total > r.Limits.MaxRowBytes {
			return &PreflightError{o.StableID, 0, "row_bytes", ErrLimit}
		}
		return visit(row)
	}
}
