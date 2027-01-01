package value

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
)

func pgColumn(name string, p, s int) catalog.Column {
	return catalog.Column{Name: "v", Type: name, Precision: p, Scale: s, Nullable: true, Postgres: &catalog.PostgresType{Family: "builtin", Modifier: s}}
}

func TestPostgresGoldenFields(t *testing.T) {
	// Hand-authored tags and payloads. The first five bytes describe
	// ordinal 1 and its logical domain. An empty value still has marker 1.
	for _, v := range []struct {
		name string
		p, s int
		in   any
		tag  byte
		want string
	}{
		{"numeric", 5, -2, "-1234500", 16, "-1234500"},
		{"numeric", 3, 6, "0.000123", 16, "0.000123"},
		{"numeric", 80, 24, "123456789012345678901234567890123456789.123456789012345678901200", 16, "123456789012345678901234567890123456789.1234567890123456789012"},
		{"numeric", 0, 0, "-0.000", 16, "0"},
		{"numeric", 0, 0, "NaN", 16, "NaN"},
		{"timestamp", 0, 6, "0001-01-01 00:00:00.001 BC", 17, "0001-01-01 00:00:00.001000 BC"},
		{"timestamp", 0, 6, "294276-12-31 23:59:59.999999", 17, "294276-12-31 23:59:59.999999"},
		{"timestamptz", 0, 6, "2024-02-29 23:59:59.000001+00", 18, "2024-02-29 23:59:59.000001Z"},
		{"time", 0, 0, "24:00:00", 19, "24:00:00.000000"},
		{"bytea", 0, 0, []byte{0, 0xff, 1}, 8, "\x00\xff\x01"},
		{"bytea", 0, 0, []byte{}, 8, ""},
		{"uuid", 0, 0, []byte{0, 17, 34, 51, 68, 85, 102, 119, 136, 153, 170, 187, 204, 221, 238, 255}, 9, "\x00\x11\x22\x33\x44\x55\x66\x77\x88\x99\xaa\xbb\xcc\xdd\xee\xff"},
		{"text", 0, 0, "", 4, ""},
		{"text", 0, 0, "中🙂e\u0301  ", 4, "中🙂e\u0301  "},
		{"boolean", 0, 0, true, 5, "\x01"},
		{"boolean", 0, 0, false, 5, "\x00"},
		{"json", 0, 0, ` {"d":1,"d":9007199254740993} `, 20, ` {"d":1,"d":9007199254740993} `},
		{"jsonb", 0, 0, `{"d": 9007199254740993.000}`, 21, `{"d": 9007199254740993.000}`},
	} {
		col := pgColumn(v.name, v.p, v.s)
		e, err := NewVersion(PostgresVersion, "table", "mapping", []catalog.Column{col})
		if err != nil {
			t.Fatalf("%s: %v", v.name, err)
		}
		data, err := e.Encode([]any{v.in})
		golden := []byte{0, 0, 0, 1, v.tag, 1, 0, 0, 0, 0, 0, 0, 0, byte(len(v.want))}
		if err != nil || string(data) != string(golden)+v.want {
			t.Errorf("%s %v got %s %v", v.name, v.in, hex.EncodeToString(data), err)
		}
		if b, err := e.Encode([]any{nil}); err != nil || string(b) != string([]byte{0, 0, 0, 1, v.tag, 0, 0, 0, 0, 0, 0, 0, 0, 0}) {
			t.Error("null", v.name)
		}
		if _, err := New("table", "mapping", []catalog.Column{col}); err == nil {
			t.Fatal("v2 accepted new declaration")
		}
	}
}

func TestPostgresRejectsLoss(t *testing.T) {
	for _, v := range []struct {
		name string
		p, s int
		in   any
	}{
		{"numeric", 0, 0, "Infinity"}, {"numeric", 0, 0, "-Infinity"}, {"numeric", 0, 0, "NaN "}, {"numeric", 0, 0, 1.2}, {"numeric", 0, 0, "1e4"},
		{"numeric", 3, -2, "12301"}, {"numeric", 3, -2, "100000"}, {"numeric", 3, 6, "0.001"}, {"numeric", 4, 2, "1.001"},
		{"numeric", 0, 0, strings.Repeat("1", 131073)}, {"numeric", 0, 0, "0." + strings.Repeat("1", 16384)},
		{"timestamp", 0, 6, "2023-02-29 01:02:03"}, {"timestamp", 0, 6, "infinity"}, {"timestamptz", 0, 6, "2024-02-29 00:00:00+01"},
		{"time", 0, 3, "24:00:00.001"}, {"time", 0, 3, "12:00:00.0001"}, {"time", 0, 6, "00:00:60"},
		{"json", 0, 0, `{"x":]`}, {"jsonb", 0, 0, "\xff"}, {"uuid", 0, 0, []byte{1}}, {"text", 0, 0, "\xff"},
	} {
		d, err := Describe(pgColumn(v.name, v.p, v.s))
		if err != nil || d.Check(v.in) == nil {
			t.Errorf("%s bad domain %v", v.name, err)
		}
	}
}
