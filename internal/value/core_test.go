package value_test

import (
	"encoding/hex"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/value"
)

func TestCoreGolden(t *testing.T) {
	// Each field was specified independently of the Go encoder. Checked
	// with Python struct.pack(">IBBQ", ordinal, tag, present, len(payload)),
	// compact JSON and hashlib, with no production code in the calculation.
	const frames = "000000010101000000000000000800000000000000ff" +
		"00000002020100000000000000088000000000000000" +
		"0000000303010000000000000028302e3030303030303030303030303030303030303030303030303030303030303030303030303031" +
		"00000004030100000000000000152d3932323333373230333638353437372e35383038" +
		"000000050301000000000000000b3231343734382e33363437" +
		"000000060401000000000000000fe4b8ade69687f09fa7aa65cc812020" +
		"0000000704010000000000000000" +
		"000000080501000000000000000101" +
		"000000090601000000000000000480000000" +
		"0000000a070100000000000000083ff8000000000000" +
		"0000000b0801000000000000000400ff0001" +
		"0000000c08010000000000000000" +
		"0000000d08000000000000000000" +
		"0000000e0901000000000000001000112233445566778899aabbccddeeff" +
		"0000000f0a0100000000000000080000000080ff0102" +
		"000000100b01000000000000000a303030312d30312d3031" +
		"000000110c01000000000000001032333a35393a35392e31323334353637" +
		"000000120d01000000000000001b393939392d31322d33315432333a35393a35392e39393939393939" +
		"000000130e01000000000000001c323032342d30332d30315430303a32393a35392e313233343536375a" +
		"000000140f010000000000000022323032342d30332d30315430303a32393a35392e313233343536375a2d30303a3330"
	const schema = "6c968f03ca6b4142747d2f017eb07900ad97ea0bf6e80727757981785f178643"
	const digest = "a351ca887e3f7fd3cc31f0cac7f2009f916da1eaac1762f57ae9bde71bd7a4b4"
	columns := []catalog.Column{
		{Name: "a", Type: "tinyint"}, {Name: "b", Type: "bigint"},
		{Name: "c", Type: "decimal", Precision: 38, Scale: 38},
		{Name: "d", Type: "money", Precision: 19, Scale: 4}, {Name: "e", Type: "smallmoney", Precision: 10, Scale: 4},
		{Name: "f", Type: "nvarchar", MaxBytes: 48}, {Name: "g", Type: "varchar", MaxBytes: 2},
		{Name: "h", Type: "bit"}, {Name: "i", Type: "real"}, {Name: "j", Type: "float"},
		{Name: "k", Type: "binary", MaxBytes: 4}, {Name: "l", Type: "varbinary", MaxBytes: 3, Nullable: true},
		{Name: "m", Type: "varbinary", MaxBytes: 3, Nullable: true}, {Name: "n", Type: "uniqueidentifier"}, {Name: "o", Type: "timestamp"},
		{Name: "p", Type: "date"}, {Name: "q", Type: "time", Scale: 7}, {Name: "r", Type: "datetime2", Scale: 7},
		{Name: "s", Type: "timestamptz", Scale: 7}, {Name: "t", Type: "datetimeoffset", Scale: 7},
	}
	z := time.Date(2024, 2, 29, 23, 59, 59, 123456700, time.FixedZone("", -1800))
	row := []any{int64(255), int64(math.MinInt64), "0.00000000000000000000000000000000000001", "-922337203685477.5808", "214748.3647",
		"中文🧪e\u0301  ", "", true, math.Copysign(0, -1), 1.5, []byte{0, 255, 0, 1}, []byte{}, nil,
		[]byte{0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff},
		[]byte{0, 0, 0, 0, 128, 255, 1, 2}, time.Time{}, z, time.Date(9999, 12, 31, 23, 59, 59, 999999900, time.UTC), z, z}
	enc, err := value.New("core", "sqlserver_dm8_core_v2", columns)
	if err != nil || hex.EncodeToString(enc.Schema[:]) != schema {
		t.Fatal("v2 schema", err)
	}
	b, err := enc.Encode(row)
	if err != nil || hex.EncodeToString(b) != frames {
		t.Fatal("v2 fields", err)
	}
	h, err := enc.RowHash(row)
	if err != nil || hex.EncodeToString(h[:]) != digest {
		t.Fatal("v2 digest", err)
	}
	// V06. Both readers could make identical mistakes. Compare a deliberately
	// misdecoded projection to the independently specified frames above.
	wrong := slices.Clone(row)
	wrong[2] = "0"
	wrong[11] = nil
	wrong[13] = []byte{0x33, 0x22, 0x11, 0, 0x55, 0x44, 0x77, 0x66, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	wrong[18], wrong[19] = z.UTC(), z.UTC()
	if diff, err := enc.Differences(row, wrong); err != nil || !slices.Equal(diff, []int{2, 11, 13, 19}) {
		t.Fatal("lost decimal, empty binary, UUID layout or offset differences", diff, err)
	}
	if got, err := enc.Encode(wrong); err != nil || hex.EncodeToString(got) == frames {
		t.Fatal("shared reader errors survived golden check")
	}
	row[18] = z.UTC()
	if got, err := enc.RowHash(row); err != nil || got != h {
		t.Fatal("same instant differs")
	}
	row[19] = z.UTC()
	if got, err := enc.RowHash(row); err != nil || got == h {
		t.Fatal("lost original offset")
	}
	if _, err := value.NewVersion(value.LegacyVersion, "core", "old", columns); err == nil {
		t.Fatal("v2 types admitted in v1")
	}
}

func TestIEEEGolden(t *testing.T) {
	for _, tt := range []struct {
		v              float64
		single, double string
	}{
		{0, "00000000", "0000000000000000"},
		{math.Copysign(0, -1), "80000000", "8000000000000000"},
		{math.Inf(1), "7f800000", "7ff0000000000000"},
		{math.Inf(-1), "ff800000", "fff0000000000000"},
		{math.NaN(), "7fc00000", "7ff8000000000000"},
		{math.Float64frombits(0xfff0123456789abc), "7fc00000", "7ff8000000000000"},
		{math.MaxFloat32, "7f7fffff", "47efffffe0000000"},
	} {
		enc, err := value.New("t", "m", []catalog.Column{{Type: "real"}, {Type: "float"}})
		if err != nil {
			t.Fatal(err)
		}
		data, err := enc.Encode([]any{tt.v, tt.v})
		want := "0000000106010000000000000004" + tt.single + "0000000207010000000000000008" + tt.double
		if err != nil || hex.EncodeToString(data) != want {
			t.Fatal("unexpected IEEE representation")
		}
	}
}

func TestRejectInexactValues(t *testing.T) {
	for _, tt := range []struct {
		col catalog.Column
		v   any
	}{
		{catalog.Column{Type: "money", Precision: 19, Scale: 4}, "922337203685477.5808"},
		{catalog.Column{Type: "money", Precision: 19, Scale: 4}, "-922337203685477.5809"},
		{catalog.Column{Type: "smallmoney", Precision: 10, Scale: 4}, "214748.3648"},
		{catalog.Column{Type: "smallmoney", Precision: 10, Scale: 4}, "-214748.3649"},
		{catalog.Column{Type: "numeric", Precision: 38, Scale: 38}, "1.0"},
		{catalog.Column{Type: "decimal", Precision: 38}, "100000000000000000000000000000000000000"},
		{catalog.Column{Type: "real"}, math.Nextafter(1, 2)},
		{catalog.Column{Type: "bit"}, int64(1)},
		{catalog.Column{Type: "binary", MaxBytes: 2}, []byte{1}},
		{catalog.Column{Type: "varbinary", MaxBytes: 1}, []byte{1, 2}},
		{catalog.Column{Type: "rowversion"}, []byte{1, 2}},
		{catalog.Column{Type: "uniqueidentifier"}, make([]byte, 15)},
		{catalog.Column{Type: "nvarchar", MaxBytes: 2}, "🧪"},
		{catalog.Column{Type: "datetimeoffset"}, time.Date(1, 1, 1, 0, 0, 0, 0, time.FixedZone("", 3600))},
		{catalog.Column{Type: "datetimeoffset"}, time.Date(2024, 1, 1, 0, 0, 0, 0, time.FixedZone("", 1))},
		{catalog.Column{Type: "datetime2", Scale: 7}, time.Date(2000, 1, 1, 0, 0, 0, 1, time.UTC)},
		{catalog.Column{Type: "date"}, time.Date(2000, 1, 1, 0, 1, 0, 0, time.UTC)},
	} {
		domain, err := value.Describe(tt.col)
		if err != nil || domain.Check(tt.v) == nil {
			t.Error("range check", tt.col.Type, err)
		}
	}
	for _, c := range []catalog.Column{
		{Type: "decimal", Precision: 39}, {Type: "decimal", Precision: 8, Scale: -1}, {Type: "numeric", Precision: 5, Scale: 6},
		{Type: "money", Precision: 19, Scale: 2}, {Type: "datetime2", Scale: 8}, {Type: "time", Scale: -1},
	} {
		if _, err := value.Describe(c); err == nil {
			t.Error("invalid declaration", c)
		}
	}
}
