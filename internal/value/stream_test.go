package value_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/value"
)

type segments struct {
	data    []byte
	step    int
	failure error
}

func (s *segments) Read(p []byte) (int, error) {
	if len(p) > 32<<10 {
		return 0, errors.New("unbounded read")
	}
	if len(s.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.data[:min(len(s.data), s.step)])
	s.data = s.data[n:]
	if len(s.data) == 0 {
		return n, s.failure
	}
	return n, nil
}

func TestSegmentedBinaryHashesTheCanonicalFrame(t *testing.T) {
	data := bytes.Repeat([]byte{0xff, 0, 1, 0x80, 9}, (8<<20)/5+1)
	e, err := value.New("table", "rules", []catalog.Column{{Type: "int"}, {Type: "varbinary", MaxBytes: len(data), Nullable: true}, {Type: "nvarchar", MaxBytes: 130000}})
	if err != nil {
		t.Fatal(err)
	}
	row := []any{int64(-8), data, strings.Repeat("中", 42000)}
	want, err := e.RowHash(row)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []int{17, 4093, 32768, len(data)} {
		reader := &segments{data, step, io.EOF}
		row[1] = value.BinaryStream{Size: int64(len(data)), Reader: reader}
		if got, err := e.RowHash(row); err != nil || got != want || len(reader.data) != 0 {
			t.Fatal("hash changed with segmentation", step, err)
		}
	}
	failure := errors.New("terminal error with last bytes")
	for _, s := range []value.BinaryStream{
		{Size: -1, Reader: bytes.NewReader(nil)},
		{Size: 1, Reader: bytes.NewReader(nil)},
		{Size: 0, Reader: bytes.NewReader([]byte{1})},
		{Size: int64(len(data)) + 1, Reader: bytes.NewReader(nil)},
		{Size: 1, Reader: &segments{[]byte{1}, 1, failure}},
		{Size: 0},
	} {
		row[1] = s
		if h, err := e.RowHash(row); err == nil || h != (value.Hash{}) {
			t.Fatal("published hash of an invalid stream", s.Size)
		}
	}
	row[1] = value.BinaryStream{Size: 0, Reader: bytes.NewReader(nil)}
	if _, err := e.Encode(row); err == nil {
		t.Fatal("hash-only stream escaped into whole-value encoding")
	}
	empty, err := e.RowHash(row)
	if err != nil {
		t.Fatal(err)
	}
	row[1] = nil
	if null, err := e.RowHash(row); err != nil || null == empty {
		t.Fatal("empty stream collapsed to SQL NULL")
	}
}

// The input is allocated outside the measured section. Increasing the
// value length must not require another row-sized encoding buffer.
func BenchmarkSegmentedBinaryHash(b *testing.B) {
	for _, size := range []int{64 << 10, 8 << 20} {
		b.Run(fmt.Sprintf("bytes=%d", size), func(b *testing.B) {
			enc, err := value.New("table", "rules", []catalog.Column{{Type: "varbinary", MaxBytes: size}})
			if err != nil {
				b.Fatal(err)
			}
			data := make([]byte, size)
			src := bytes.NewReader(data)
			row := []any{value.BinaryStream{Size: int64(size), Reader: src}}
			b.ReportAllocs()
			b.SetBytes(int64(size))
			for b.Loop() {
				src.Reset(data)
				if _, err := enc.RowHash(row); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
