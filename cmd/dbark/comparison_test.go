package main_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/failure"
	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/value"
)

func (m migration) sortMemory(pageRows int) int64 {
	return (128 << m.plan.Verification.BucketBits) + (128 << 10) + int64(pageRows)*8*32
}

// Leave room for one sort page in memory but not on disk. A page of
// two rows fails in the visitor at the first chunk boundary, a larger
// one fails later in the stream or while finalizing the sort after EOF.
func (m migration) failComparisonSort(t *testing.T, dir string, pageRows int) {
	t.Helper()
	memory := m.sortMemory(pageRows)
	m.yaml = strings.Replace(m.yaml, "limits: {", fmt.Sprintf("limits: {memory_budget_bytes: %d, ", memory), 1)
	m.limitPackageScratch(t, dir, 1)
}

func TestCaptureSQLServerEvidenceInterruptedComparison(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dbarkfaults"), "", "")
	m.attest(t, "frozen_writes")
	for _, tc := range []struct {
		name     string
		pageRows int
	}{
		{"unchanged", 3}, {"count", 1}, {"early_boundary", 1},
		{"at_boundary", 2}, {"later_chunk", 3}, {"after_eof", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, dir := m.exportArgs(tc.name), m.file(tc.name)
			// All three ranges already exist. Only the independent live
			// comparison, not a block re-export, will read the edited row.
			for range 3 {
				m.interruptExport(t, dir, "after_keyed_block", args...)
			}
			before := exportFiles(t, dir)
			func() {
				m.failComparisonSort(t, dir, tc.pageRows)
				defer writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
				switch tc.name {
				case "unchanged":
				case "count":
					m.db.SQL(t, `INSERT dbark8.dbo.[order"line]]s] ([a]]b],fixed) VALUES (1,'new')`)
					defer m.db.SQL(t, `DELETE dbark8.dbo.[order"line]]s] WHERE [a]]b]=1`)
				case "early_boundary":
					// Preserve the total count but reach the first inclusive
					// upper bound with only one of the two approved rows.
					m.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET [a]]b]=1 WHERE [a]]b]=-9223372036854775808`)
					defer m.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET [a]]b]=-9223372036854775808 WHERE [a]]b]=1`)
				default:
					m.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET tag=N'changed' WHERE [a]]b]=-3`)
					defer m.db.SQL(t, `UPDATE dbark8.dbo.[order"line]]s] SET tag=N'' WHERE [a]]b]=-3`)
				}
				out := m.bin.RunIn(t, m.dir, m.env, args...)
				m.safe(t, out.Stdout+out.Stderr)
				if out.Code != 3 || out.Stdout != "" || !strings.Contains(out.Stderr, "verification memory or temporary disk budget") {
					t.Fatal("expected the independent sort to fail", out)
				}
			}()
			after := exportFiles(t, dir)
			if tc.name == "unchanged" {
				if !maps.Equal(before, after) {
					t.Fatal("sort failure alone invalidated the export")
				}
				m.cli(t, 0, args...)
				return
			}
			if after["source-interrupted"] == "" || m.cli(t, 3, args...) != "" {
				t.Fatal("sort failure hid previously observed drift")
			}
			delete(after, "source-interrupted")
			if !maps.Equal(before, after) {
				t.Fatal("comparison failure changed the export files")
			}
		})
	}
}

func TestCaptureSQLServerEvidenceComparisonFailure(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("requires SQL Server")
	}
	m := prepare(t, testkit.Build(t, "dbark"), "", "")
	// Exceed the socket buffers so closing the relay at the first
	// chunk boundary interrupts a real, unfinished SQL Server stream.
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.large19 (id int NOT NULL PRIMARY KEY, n int, payload varbinary(5000))
INSERT dbo.large19
SELECT TOP (4096) ROW_NUMBER() OVER(ORDER BY (SELECT NULL)), 1, CONVERT(varbinary(5000), REPLICATE('x',5000))
FROM sys.all_objects AS a CROSS JOIN sys.all_objects AS b
CREATE TABLE dbo.nullable19 (n int)
INSERT dbo.nullable19 VALUES (1),(1),(NULL)
CREATE TABLE dbo.bounds19 (n int, payload varbinary(16))
INSERT dbo.bounds19 VALUES (NULL,0x01),(NULL,0x01),(NULL,0x01)`)
	m.dir = t.TempDir()
	m.approve(t)
	m.attest(t, "frozen_writes")
	sealed := m.capture(t, "capture.json", 0)
	c, err := config.Load(m.file("migration.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	tables := m.plan.Tables()
	dsn := strings.TrimPrefix(m.env[0], "SRC8=")
	const (
		changeValue = "UPDATE dbark8.dbo.large19 SET n=2 WHERE id=1"
		changeNull  = "UPDATE dbark8.dbo.large19 SET n=NULL WHERE id=1"
		restore     = "UPDATE dbark8.dbo.large19 SET n=1 WHERE id=1"
	)
	for _, tc := range []struct {
		name, table, fault string
		failAfter          int
		change, restore    string
	}{
		{"disconnect", "large19", "disconnect", 2, "", ""},
		{"digest_then_disconnect", "large19", "disconnect", 2, changeValue, restore},
		{"null_then_disconnect", "large19", "disconnect", 1, changeNull, restore},
		{"value_limit", "large19", "limit", 0, "", ""},
		{"null_then_value_limit", "large19", "limit", 0, changeNull, restore},
		{"transfer_writer", "large19", "writer", 0, "", ""},
		{"transfer_null", "large19", "writer", 0, changeNull, restore},
		{"transfer_digest", "large19", "writer", 0, changeValue, restore},
		{"heap_sort", "nullable19", "sort", 4, "", ""},
		{"heap_nulls_then_sort", "nullable19", "sort", 4, "UPDATE dbark8.dbo.nullable19 SET n=2 WHERE n IS NULL", "UPDATE dbark8.dbo.nullable19 SET n=NULL WHERE n=2"},
		{"heap_prefix", "nullable19", "sort", 1, "", ""},
		{"heap_first_value", "bounds19", "sort", 1, "UPDATE dbark8.dbo.bounds19 SET n=1", "UPDATE dbark8.dbo.bounds19 SET n=NULL"},
		{"heap_first_null", "bounds19", "sort", 1, "UPDATE dbark8.dbo.bounds19 SET payload=NULL", "UPDATE dbark8.dbo.bounds19 SET payload=0x01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := slices.IndexFunc(tables, func(o plan.Entry) bool { return o.Name == tc.table })
			if i < 0 {
				t.Fatal("missing source table")
			}
			o, table := tables[i], sealed.Tables[i]
			dir := m.file(tc.name)
			root, err := artifact.NewPrivateRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			var proxy *faultproxy.Proxy
			t.Setenv("SRC8", dsn)
			if tc.fault == "disconnect" {
				proxy, err = faultproxy.Start(t.Context(), m.db.Address)
				if err != nil {
					t.Fatal(err)
				}
				defer proxy.Close()
				t.Setenv("SRC8", strings.Replace(dsn, m.db.Address, proxy.Address(), 1))
			}
			r, err := capture.OpenRun(t.Context(), c, m.plan, m.file("freeze.json"), dir, sealed.Epoch)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if err := r.AttachSpools(t.Context(), c, sealed); err != nil {
				t.Fatal(err)
			}
			changed := tc.change != ""
			func() {
				if changed {
					m.db.SQL(t, tc.change)
					defer m.db.SQL(t, tc.restore)
				}
				switch tc.fault {
				case "limit":
					// The last column hits a local limit after n was decoded.
					r.Limits.MaxValueBytes = 64
					_, err := r.FullScan(t.Context(), o, table, func([]any) error {
						t.Fatal("row escaped the local limit")
						return nil
					})
					if !errors.Is(err, capture.ErrLimit) {
						t.Fatal("expected the local value limit", err)
					}
				case "writer":
					// A one-row batch flushes as the second row completes
					// the first range. Check it before invoking the writer.
					r.Limits.BatchRows = 1
					stopped := errors.New("writer stopped")
					_, err := r.Transfer(t.Context(), o, table, table.Chunks[0], func(...capture.Row) error {
						if changed {
							t.Error("writer reached after conclusive source drift")
						}
						return stopped
					})
					want := stopped
					if changed {
						want = artifact.ErrInvalid
					}
					if !errors.Is(err, want) {
						t.Fatal("unexpected transfer failure", err)
					}
				case "sort":
					// Fail on the first row or at finalization after EOF.
					enc, err := value.New(o.StableID, m.plan.Rules, o.Columns)
					if err != nil {
						t.Fatal(err)
					}
					r.Limits.TempDiskBudgetBytes = 1
					r.Limits.MemoryBudgetBytes = m.sortMemory(tc.failAfter)
					_, _, err = r.MeasureSource(t.Context(), root, enc, o, table)
					if !errors.Is(err, multiset.ErrBudget) {
						t.Fatal("expected an interrupted heap sort", err)
					}
				case "disconnect":
					var n int64
					_, err = r.FullScan(t.Context(), o, table, func(_ []any) error {
						n++
						if n == int64(tc.failAfter) {
							_, stat := root.Stat("source-interrupted")
							if changed && stat != nil || !changed && !os.IsNotExist(stat) {
								t.Error("wrong marker before stream disconnect", stat)
							}
							proxy.Close()
						}
						return nil
					})
					if n < int64(tc.failAfter) || n >= table.Rows || err == nil || failure.Classify(err) != failure.Connection {
						t.Fatalf("expected connection loss during comparison, read %d/%d, class %s", n, table.Rows, failure.Classify(err))
					}
				default:
					t.Fatal("unknown comparison failure", tc.fault)
				}
			}()
			t.Setenv("SRC8", dsn)
			retry, err := capture.OpenRun(t.Context(), c, m.plan, m.file("freeze.json"), dir, sealed.Epoch)
			if retry != nil {
				retry.Close()
			}
			var want error
			if changed {
				want = failure.ErrContinuity
			}
			if !errors.Is(err, want) {
				t.Fatal("unexpected retry after the original was restored", err)
			}
		})
	}
}
