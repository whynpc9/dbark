package capture

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/value"
)

func TestPreflightExactBoundaries(t *testing.T) {
	read := func(c catalog.Column, v any, ok bool) any {
		t.Helper()
		got, _, _, err := decodeField(c, v, false, plan.Rules)
		if (err == nil) != ok {
			t.Fatalf("unexpected %s preflight: %v", c.Type, err)
		}
		return got
	}
	clock := catalog.Column{Type: "time", Scale: 7}
	v := time.Date(1, 1, 1, 23, 59, 59, 999999000, time.UTC)
	read(clock, v, true)
	read(clock, v.Add(100*time.Nanosecond), false)
	date := catalog.Column{Type: "date"}
	for _, day := range []int{4, 5, 10, 14, 15} {
		read(date, time.Date(1582, 10, day, 0, 0, 0, 0, time.UTC), day == 4 || day == 15)
	}
	for _, mins := range []int{-840, -780, -779, -30, 0, 345, 840, 841} {
		ts := time.Date(2024, 2, 29, 23, 59, 59, 123456700, time.FixedZone("", mins*60))
		read(catalog.Column{Type: "datetimeoffset", Scale: 7}, ts, mins >= -779 && mins <= 840)
	}
	for _, f := range []float64{math.NaN(), math.Inf(-1), math.Inf(1)} {
		read(catalog.Column{Type: "float"}, f, false)
	}
	read(catalog.Column{Type: "real"}, math.MaxFloat64, false)
	read(catalog.Column{Type: "real"}, float64(math.MaxFloat32), true)
	read(catalog.Column{Type: "float"}, math.SmallestNonzeroFloat64, true)
	read(catalog.Column{Type: "decimal", Precision: 4, Scale: 2}, "1.001", false)
	read(catalog.Column{Type: "decimal", Precision: 4, Scale: 2}, 1.0, false)
	read(catalog.Column{Type: "decimal", Precision: 4, Scale: 2}, "100.00", false)
	read(catalog.Column{Type: "decimal", Precision: 4, Scale: 2}, "-99.99", true)
	guid := catalog.Column{Type: "uniqueidentifier"}
	b := read(guid, "00112233-4455-6677-8899-AABBCCDDEEFF", true).([]byte)
	if hex.EncodeToString(b) != "00112233445566778899aabbccddeeff" {
		t.Fatal("UUID byte order")
	}
	for _, bad := range []any{"00112233445566778899AABBCCDDEEFF", "00112233-4455-6677-8899-AABBCCDDEEFG", b} {
		read(guid, bad, false)
	}
	read(catalog.Column{Type: "timestamp"}, v, false)
	read(catalog.Column{Type: "rowversion"}, make([]byte, 7), false)
	if b := read(catalog.Column{Type: "varbinary", MaxBytes: 1}, []byte(nil), true).([]byte); b == nil || len(b) != 0 {
		t.Fatal("empty binary became null")
	}
	text := catalog.Column{Type: "nvarchar", MaxBytes: 8}
	for _, raw := range [][]byte{{1}, {0, 0xd8}, {0, 0xdc}, {0, 0xd8, 32, 0}} {
		read(text, raw, false)
	}
	if got := read(text, []byte{0x3e, 0xd8, 0xea, 0xdd, 32, 0}, true); got != "🧪 " {
		t.Fatal("supplementary character changed")
	}
	b = read(catalog.Column{Type: "binary", MaxBytes: 3}, []byte{0, 128, 0}, true).([]byte)
	if !bytes.Equal(b, []byte{0, 128, 0}) {
		t.Fatal("raw binary changed")
	}
}

func TestPreflightDiagnosticsAndLimits(t *testing.T) {
	r := Reader{}
	r.Plan.Rules = plan.Rules
	r.Plan.Target.InlineBytes = 7900
	r.Limits.MaxValueBytes = 7900
	r.Profile.Profile.Capabilities = map[string]profile.Capability{
		"max_verified_value_bytes": {VerifiedBytes: 8000}, "max_verified_row_bytes": {VerifiedBytes: 16000},
	}
	o := plan.Entry{Object: catalog.Object{StableID: "table", Structure: catalog.Structure{Columns: []catalog.Column{
		{Name: "sensitive", Ordinal: 5, Type: "numeric", Precision: 4, Scale: 2},
	}}}, Mappings: []plan.Mapping{{Preflight: "precision_scale_range"}}}
	_, err := r.decode(o, Row{"98765432.100"}, nil)
	if !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), "table_id=table column_ordinal=5 check=precision_scale_range") ||
		strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), "98765432") {
		t.Fatal("unsafe or missing diagnostic")
	}
	o.Columns = []catalog.Column{{Type: "binary", MaxBytes: 4100, Nullable: true}, {Type: "varbinary", MaxBytes: 4000}}
	if _, err := r.decode(o, Row{nil, make([]byte, 4000)}, nil); !errors.Is(err, ErrLimit) || !errors.Is(err, ErrValue) {
		t.Fatal("nullable fixed column lost its slot")
	}
	if _, err := r.decode(o, Row{nil, make([]byte, 3000)}, nil); err != nil {
		t.Fatal(err)
	}
	// Match the planner's exact boundary, including a nullable fixed slot.
	fixed := plan.Entry{Object: catalog.Object{Structure: catalog.Structure{Columns: []catalog.Column{
		{Type: "int"}, {Type: "binary", MaxBytes: 7826, Nullable: true},
	}}}}
	for _, raw := range []any{nil, make([]byte, 7826)} {
		if _, err := r.decode(fixed, Row{int64(1), raw}, nil); err != nil {
			t.Fatal("exact fit refused", err)
		}
	}
	fixed.Columns[1].MaxBytes++
	for _, raw := range []any{nil, make([]byte, 7827)} {
		if _, err := r.decode(fixed, Row{int64(1), raw}, nil); !errors.Is(err, ErrLimit) {
			t.Fatal("oversized fixed slot accepted")
		}
	}
	r.Limits.MaxRowBytes = 2999
	if _, err := r.decode(o, Row{nil, make([]byte, 3000)}, nil); !errors.Is(err, ErrLimit) || errors.Is(err, ErrValue) || !strings.Contains(err.Error(), "check=row_bytes") {
		t.Fatal("local row budget must be distinct from value or continuity failure", err)
	}
	r.Limits.MaxRowBytes = 3000
	if _, err := r.decode(o, Row{nil, make([]byte, 3000)}, nil); err != nil {
		t.Fatal("exact row budget rejected", err)
	}
	r.Limits.MaxValueBytes = 2048
	if _, err := r.decode(o, Row{nil, make([]byte, 3000)}, nil); !errors.Is(err, ErrLimit) || errors.Is(err, ErrValue) {
		t.Fatal("local budget reported as a value contract violation")
	}
	r.Profile.Profile.Capabilities["max_verified_value_bytes"] = profile.Capability{VerifiedBytes: 2000}
	if _, err := r.decode(o, Row{nil, make([]byte, 3000)}, nil); !errors.Is(err, ErrLimit) || !errors.Is(err, ErrValue) {
		t.Fatal("local budget hid an approved target limit violation")
	}
}

func TestCaptureRequiresBoundPreflight(t *testing.T) {
	p, m := sample(t, []int64{1, 2, 3}, 2)
	p.Objects[0].Mappings = []plan.Mapping{{Column: 1, Canonical: value.Type{Kind: "time"}, Narrowing: true}}
	if m.Validate(p) == nil {
		t.Fatal("missing preflight")
	}
	m.Tables[0].Preflight = []Domain{{Column: 1, Checked: 3, NonNull: 3, Decision: "exact", Narrowing: true}}
	if err := m.Validate(p); err != nil {
		t.Fatal(err)
	}
	want := m.Tables[0].Preflight[0]
	for _, mutate := range []func(*Domain){
		func(d *Domain) { d.Checked-- }, func(d *Domain) { d.NonNull-- }, func(d *Domain) { d.Column++ },
		func(d *Domain) { d.Narrowing = false }, func(d *Domain) { d.Decision = "unchecked" },
	} {
		d := want
		mutate(&d)
		m.Tables[0].Preflight[0] = d
		if m.Validate(p) == nil {
			t.Fatal("accepted inconsistent domain evidence")
		}
	}
	m.Tables[0].Preflight[0] = want
	m.Encoding = LegacyEncoding
	if m.Validate(p) == nil {
		t.Fatal("accepted v1 capture under v2 rules")
	}
}
