package value_test

import (
	"encoding/hex"
	"math"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/value"
)

func TestCanonicalVector(t *testing.T) {
	// These frames and hashes were independently constructed with Python
	// struct.pack(">IBBQ", ...), UTF-8, compact JSON and hashlib.sha256.
	const frames = "00000001020100000000000000088000000000000000" +
		"000000020101000000000000000800000000000000ff" +
		"0000000302010000000000000008ffffffffffff8000" +
		"0000000402010000000000000008000000007fffffff" +
		"00000005030100000000000000282d3132333435363738393031323334353637383930313233343536373839302e3132333435363738" +
		"0000000604010000000000000004e4b8ad20" +
		"0000000704010000000000000009f09fa7aa65cc812020" +
		"0000000804000000000000000000" +
		"0000000904010000000000000000"
	const schema = "824d5a23c4ad6102a2ccfa91c772314b9a6d1ef9e7864d90d0d157f98f48da77"
	const hash = "b24d7d610ceb82b189198d863da801eb595b3ad7081408310a1db57727fdb5d4"
	columns := []catalog.Column{
		{Name: "id", Type: "bigint"}, {Name: "u", Type: "tinyint"}, {Name: "small", Type: "smallint"}, {Name: "qty", Type: "int"},
		{Name: "d", Type: "numeric", Precision: 38, Scale: 8}, {Name: "ch", Type: "nchar", MaxBytes: 4},
		{Name: "t", Type: "nvarchar", MaxBytes: 16, Nullable: true}, {Name: "n", Type: "varchar", MaxBytes: 8, Nullable: true},
		{Name: "e", Type: "varchar", MaxBytes: 8, Nullable: true},
	}
	row := []any{int64(math.MinInt64), int64(255), int64(-32768), int64(math.MaxInt32),
		"-123456789012345678901234567890.12345678", "中 ", "🧪e\u0301  ", nil, ""}
	e, err := value.NewVersion(value.LegacyVersion, "orders", "basic", columns)
	if err != nil || hex.EncodeToString(e.Schema[:]) != schema {
		t.Fatal("unexpected schema", err)
	}
	data, err := e.Encode(row)
	if err != nil || hex.EncodeToString(data) != frames {
		t.Fatal("incorrect field encoding", err)
	}
	h, err := e.RowHash(row)
	if err != nil || hex.EncodeToString(h[:]) != hash {
		t.Fatal("incorrect row digest", err)
	}
	columns[4].Type = "decimal"
	columns[6].Collation = "different"
	other, err := value.NewVersion(value.LegacyVersion, "orders", "basic", columns)
	if err != nil || e.Schema != other.Schema {
		t.Fatal("physical spelling entered comparison")
	}
	for _, change := range []struct {
		i int
		v any
	}{{7, ""}, {8, nil}, {6, "🧪é  "}, {6, "🧪e\u0301 "}, {5, "中a"}} {
		r := append([]any{}, row...)
		r[change.i] = change.v
		got, err := e.RowHash(r)
		if err != nil || got == h {
			t.Fatal("lost distinction", change.i)
		}
	}
	for _, change := range []struct {
		i int
		v any
	}{{0, nil}, {1, int64(-1)}, {1, int64(256)}, {2, int64(32768)}, {3, int64(math.MaxInt64)}, {4, 1.0}, {5, "中"}, {6, "\xff"}} {
		r := append([]any{}, row...)
		r[change.i] = change.v
		if _, err := e.Encode(r); err == nil {
			t.Fatal("accepted out of range field", change.i)
		}
	}
}

func TestDecimalHasAnExactColumnScale(t *testing.T) {
	e, err := value.New("t", "m", []catalog.Column{{Name: "x", Type: "decimal", Precision: 4, Scale: 2}})
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range [][]string{{"1", "1.0", "1.00", "01.0000"}, {"0", "0.00", "-0.000", "-00.0"}, {"-99.9", "-99.900"}} {
		want, err := e.RowHash([]any{set[0]})
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range set[1:] {
			if got, err := e.RowHash([]any{v}); err != nil || got != want {
				t.Fatal("equivalent decimals differ")
			}
		}
	}
	for _, v := range []string{"1.001", "-100", "0.0099", "1e1", "NaN", "-", ".2", "0.", "1.1.2", " 1"} {
		if _, err := e.Encode([]any{v}); err == nil {
			t.Fatal("inexact decimal accepted", v)
		}
	}
}
