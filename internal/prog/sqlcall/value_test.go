package sqlcall

import (
	"bytes"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
)

// Anything but the exact form of project is no value at all.
func TestDecodeIsStrict(t *testing.T) {
	for _, c := range []struct {
		typ string
		raw any
		ok  bool
	}{
		{"int", int64(1), true}, {"int", "1", false}, {"int", 1.0, false},
		{"bit", true, true}, {"bit", int64(1), false},
		{"decimal", "1.50", true}, {"decimal", []byte("1.50"), false},
		{"uniqueidentifier", "01234567-89AB-CDEF-0123-456789ABCDEF", true}, {"uniqueidentifier", "0123456789ABCDEF0123456789ABCDEF", false}, {"uniqueidentifier", make([]byte, 16), false},
		{"date", "2024-02-29", true}, {"date", "2023-02-29", false}, {"date", "2024-2-9", false},
		{"datetime2", "2024-02-29 01:02:03.0000000", true}, {"datetime2", "2024-02-29 01:02:03", false},
		{"datetimeoffset", "2024-02-29 01:02:03.0000000 +08:00", true},
		{"nvarchar", []byte{'a', 0}, true}, {"nvarchar", []byte{}, true}, {"nvarchar", []byte{1}, false},
		{"nvarchar", []byte{0x3e, 0xd8, 0xea, 0xdd}, true}, {"nvarchar", []byte{0x3e, 0xd8}, false}, // pair, half a pair
		{"sql_variant", "x", false},
	} {
		v, err := Decode(catalog.Column{Type: c.typ}, c.raw)
		if (err == nil) != c.ok || c.ok && v == nil {
			t.Errorf("%s %v: %v %v", c.typ, c.raw, v, err)
		}
		if v, err := Decode(catalog.Column{Type: c.typ}, nil); v != nil || err != nil {
			t.Errorf("%s: NULL became %v %v", c.typ, v, err)
		}
	}
}

func TestUUIDKeepsItsWrittenOrder(t *testing.T) {
	id := []byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 1, 2, 3, 4, 5, 6, 7, 8}
	c := catalog.Column{Type: "uniqueidentifier"}
	back, err := Decode(c, Bind(c, id))
	if err != nil || !bytes.Equal(back.([]byte), id) {
		t.Fatal(back, err)
	}
}

func TestErrorCategories(t *testing.T) {
	for n, want := range map[int32]string{8134: difftest.DivideZero, 245: difftest.Conversion, 8115: difftest.Overflow, 512: difftest.Cardinality,
		515: difftest.Constraint, 547: difftest.Constraint, 2601: difftest.Constraint, 2627: difftest.Constraint,
		229: difftest.Permission, 50000: difftest.UserRaised, 50001: difftest.UserRaised, 207: difftest.OtherError} {
		if got := category(n); got != want {
			t.Errorf("%d is %s", n, got)
		}
	}
}
