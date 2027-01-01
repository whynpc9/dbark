package spool

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBlockTypedRoundTrip(t *testing.T) {
	ts := time.Date(2000, 2, 29, 12, 34, 56, 123456700, time.FixedZone("", -13*3600))
	row := []any{nil, false, true, int64(math.MinInt64), math.Copysign(0, -1), "", []byte{}, []byte{0, 255}, "🐕  ", "12345678901234567890.000000001", ts}
	b := Block{Version, "example", strings.Repeat("a", 64), strings.Repeat("d", 64), 9, 2, len(row)}
	var out bytes.Buffer
	if err := b.Encode(&out, func(add func([]any) error) error {
		if err := add(row); err != nil {
			return err
		}
		return add(row)
	}); err != nil {
		t.Fatal(err)
	}
	n := 0
	if err := b.Decode(bytes.NewReader(out.Bytes()), maxFrame, maxFrame, func(got []any) error {
		n++
		if !reflect.DeepEqual(got, row) || !math.Signbit(got[4].(float64)) {
			t.Fatal("values changed")
		}
		return nil
	}); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	skip := func([]any) error { return nil }
	other := b
	other.Number++
	if other.Decode(bytes.NewReader(out.Bytes()), maxFrame, maxFrame, skip) == nil {
		t.Fatal("wrong block")
	}
	if err := b.Decode(bytes.NewReader(out.Bytes()), maxFrame, 4, skip); !errors.Is(err, ErrLimit) {
		t.Fatal("oversized value")
	}
	gz, _ := gzip.NewReader(bytes.NewReader(out.Bytes()))
	raw, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	gz.Close()
	header, _ := b.header()
	for _, edit := range []func([]byte) []byte{
		func(p []byte) []byte { p[len(p)-1] ^= 1; return p },
		func(p []byte) []byte { binary.BigEndian.PutUint32(p[len(header):], math.MaxUint32); return p },
		func(p []byte) []byte {
			p[len(header)+4] = binaryCell
			binary.BigEndian.PutUint32(p[len(header)+5:], math.MaxUint32)
			return p
		},
		func(p []byte) []byte { return append(p, make([]byte, 8<<20)...) },
	} {
		var malicious bytes.Buffer
		z := gzip.NewWriter(&malicious)
		if _, err := z.Write(edit(bytes.Clone(raw))); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if b.Decode(&malicious, maxFrame, maxFrame, skip) == nil {
			t.Fatal("accepted invalid frame, checksum or extra output")
		}
	}
	if b.Decode(io.MultiReader(bytes.NewReader(out.Bytes()), bytes.NewReader(out.Bytes())), maxFrame, maxFrame, skip) == nil {
		t.Fatal("second gzip member")
	}
}
