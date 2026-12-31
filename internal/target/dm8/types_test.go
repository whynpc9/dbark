//go:build dm8

package dm8

import (
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
)

func TestCoreReadback(t *testing.T) {
	for _, tc := range []struct{ kind, s string }{
		{"date", "0001-01-01"}, {"time", "23:59:59.123456"},
		{"datetime2", "9999-12-31 23:59:59.9999999"},
		{"datetimeoffset", "2024-02-29 23:59:59.1234567 -00:30"},
	} {
		got, err := readValue(tc.kind, tc.s)
		if err != nil || bindValue(tc.kind, got) != tc.s {
			t.Error("temporal binding", tc.kind)
		}
		if v, err := readValue(tc.kind, nil); err != nil || v != nil {
			t.Error("null readback")
		}
	}
	for _, tc := range []struct {
		kind string
		raw  any
	}{
		{"bit", int64(2)}, {"bit", int64(-1)}, {"bit", "1"},
		{"date", "0001-01-01 12:00:00"}, {"time", "10:30:00.1234567"},
		{"datetimeoffset", "2024-02-29 23:59:59.1234567 -01:60"},
		{"datetime2", time.Time{}}, {"datetime2", "2024-02-29 23:59:59.123456"},
	} {
		if _, err := readValue(tc.kind, tc.raw); err == nil {
			t.Error("unexpected raw value accepted", tc.kind)
		}
	}
}

func TestCorePhysicalShape(t *testing.T) {
	for _, tc := range []struct {
		c     catalog.Column
		shape columnShape
	}{
		{catalog.Column{Type: "bit"}, columnShape{Type: "BIT"}},
		{catalog.Column{Type: "money", Precision: 19, Scale: 4}, columnShape{Type: "DECIMAL", Precision: 19, Scale: 4}},
		{catalog.Column{Type: "real"}, columnShape{Type: "DOUBLE PRECISION"}},
		{catalog.Column{Type: "datetimeoffset", Scale: 7}, columnShape{Type: "DATETIME WITH TIME ZONE", Scale: 7}},
		{catalog.Column{Type: "time", Scale: 7}, columnShape{Type: "TIME", Scale: 6}},
		{catalog.Column{Type: "datetime2", Scale: 7}, columnShape{Type: "TIMESTAMP", Scale: 7}},
		{catalog.Column{Type: "uniqueidentifier"}, columnShape{Type: "BINARY", Width: 16}},
		{catalog.Column{Type: "timestamp"}, columnShape{Type: "BINARY", Width: 8}},
		{catalog.Column{Type: "binary", MaxBytes: 9}, columnShape{Type: "BINARY", Width: 9}},
		{catalog.Column{Type: "varbinary", MaxBytes: 12}, columnShape{Type: "VARBINARY", Width: 12}},
	} {
		s := tc.shape
		s.Nullable = "N"
		if !s.matches(tc.c) {
			t.Error("expected match", tc.c.Type)
		}
		switch {
		case s.Width > 0:
			s.Width--
		case s.Scale > 0:
			s.Scale--
		default:
			s.Type = "REAL"
		}
		if s.matches(tc.c) {
			t.Error("replacement shape accepted", tc.c.Type)
		}
	}
}
