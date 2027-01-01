package source_test

import (
	"database/sql"
	"encoding/binary"
	"testing"

	"github.com/whynpc9/dbark/internal/source"
)

// A borrowed driver buffer may be overwritten by Next, Scan or Close.
type reuse struct {
	row  uint64
	data [8]byte
}

func (r *reuse) Next() bool { r.row++; return r.row <= 512 }
func (r *reuse) Scan(dst ...any) error {
	binary.BigEndian.PutUint64(r.data[:], r.row)
	*dst[0].(*any) = r.data[:]
	*dst[1].(*any) = sql.RawBytes(r.data[:])
	return nil
}
func (*reuse) Err() error     { return nil }
func (r *reuse) Close() error { clear(r.data[:]); return nil }

func TestQueuedRowsOwnReusedBytes(t *testing.T) {
	stream := source.NewStream(&reuse{}, 2)
	queue := make(chan []any, 512)
	for stream.Next(t.Context()) {
		row, err := stream.Row().Own()
		if err != nil {
			t.Fatal(err)
		}
		queue <- row
	}
	if stream.Err() != nil || len(queue) != cap(queue) {
		t.Fatal("unexpected EOF", stream.Err())
	}
	close(queue)
	var n uint64
	for row := range queue {
		n++
		for _, field := range row {
			buf, ok := field.([]byte)
			if !ok || len(buf) != 8 || binary.BigEndian.Uint64(buf) != n {
				t.Fatal("queued row changed after the driver reused its buffer", n)
			}
			clear(buf)
		}
	}
}
