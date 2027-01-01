package capture

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/spool"
)

func TestCrossPreflight(t *testing.T) {
	// The same guard applies when replaying a sealed package.
	civil := time.Date(1582, 10, 10, 3, 4, 5, 0, time.UTC)
	for _, canonical := range []bool{true, false} {
		for _, tc := range []struct {
			kind  string
			input any
			ok    bool
		}{
			{"time", "23:59:59.999999", true}, {"time", "24:00:00", false},
			{"timestamp", "1582-10-10 03:04:05", false}, {"timestamp", "10000-01-01 00:00:00", false},
			{"timestamp", "0001-01-01 00:00:00 BC", false}, {"timestamp", "9999-12-31 23:59:59.999999", true},
			{"timestamptz", "2024-02-29 00:00:00.000001+00", true}, {"timestamptz", "2024-02-29 00:00:00+01", false},
			{"text", strings.Repeat("🧪", 2000), true}, {"text", strings.Repeat("x", 2001), false},
			{"numeric", "NaN", false}, {"numeric", "0.000001", true},
		} {
			c := catalog.Column{Type: tc.kind, Postgres: &catalog.PostgresType{Family: "builtin", Modifier: 6}, Precision: 38, Scale: 6}
			if _, _, _, err := decodeField(c, tc.input, canonical, plan.PostgresDM8Rules); (err == nil) != tc.ok {
				t.Fatalf("wrong %s preflight %v", tc.kind, err)
			}
		}
		for _, n := range []int{0, 7800, 7801} {
			c := catalog.Column{Type: "bytea", Postgres: &catalog.PostgresType{Family: "builtin"}}
			var b any = make([]byte, n)
			if !canonical {
				b = strings.Repeat("00", n)
			}
			if _, _, _, err := decodeField(c, b, canonical, plan.PostgresDM8Rules); (err == nil) != (n <= 7800) {
				t.Fatal("binary length", n, err)
			}
		}
		c := catalog.Column{Type: "datetime2", Scale: 7}
		for _, ns := range []int{0, 100, 1000} {
			if _, _, _, err := decodeField(c, civil.Add(time.Duration(ns)), canonical, plan.SQLServerKingbaseRules); (err == nil) != (ns != 100) {
				t.Fatal("unexpected calendar or precision gate", ns, err)
			}
		}
		var embedded any = "a\x00b"
		if !canonical {
			embedded = []byte{'a', 0, 0, 0, 'b', 0}
		}
		if _, _, _, err := decodeField(catalog.Column{Type: "nvarchar", MaxBytes: 8}, embedded, canonical, plan.SQLServerKingbaseRules); err == nil {
			t.Fatal("accepted embedded NUL")
		}
	}
}

func TestCrossReadbackFrame(t *testing.T) {
	var r Reader
	r.Plan.Rules = plan.SQLServerKingbaseRules
	r.Plan.Target.InlineBytes = 16 << 20
	r.Limits.MaxValueBytes = 8 << 20
	r.Profile.Profile.Capabilities = map[string]profile.Capability{
		"max_verified_row_bytes": {VerifiedBytes: 16 << 20}, "max_verified_value_bytes": {VerifiedBytes: 8 << 20},
	}
	const columns = 131
	var o plan.Entry
	row := make(Row, columns)
	for i := range row {
		o.Columns = append(o.Columns, catalog.Column{Type: "varbinary", MaxBytes: 8000, Ordinal: i + 1})
		row[i] = make([]byte, 8000)
	}
	last := spool.MaxFrame - 4 - columns*5 - (columns-1)*8000
	for _, n := range []int{last, last + 1} {
		row[columns-1] = make([]byte, n)
		_, err := r.decode(o, row, nil)
		if n == last && err != nil || n > last && !errors.Is(err, ErrValue) {
			t.Fatal("readback size", n, err)
		}
	}
}
