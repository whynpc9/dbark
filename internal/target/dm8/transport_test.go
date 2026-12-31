//go:build dm8

package dm8

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/target"
)

func TestDMResponseWarnings(t *testing.T) {
	frame := func(code int32, data []byte) []byte {
		b := make([]byte, 64)
		binary.LittleEndian.PutUint32(b[6:10], uint32(len(data)))
		binary.LittleEndian.PutUint32(b[10:14], uint32(code))
		return append(b, data...)
	}
	// A warning pattern in a payload is opaque. Errors already surfaced
	// by the driver must retain their codes for conflict handling.
	good := bytes.Join([][]byte{frame(0, frame(121, nil)), frame(-6602, nil), frame(100, nil), frame(111, []byte("end"))}, nil)
	for width := 1; width <= len(good); width++ {
		var c checkedResponses
		for part := range slices.Chunk(good, width) {
			if !c.accept(part) {
				t.Fatal("misclassified payload or normal status", width)
			}
		}
		if c.body != 0 || c.have != 0 {
			t.Fatal("framing drift")
		}
	}
	for _, code := range []int32{1, 121, 345, -7036} {
		for split := 0; split < 64; split++ {
			var c checkedResponses
			b := frame(code, []byte("synthetic"))
			if !c.accept(b[:split]) || c.accept(b[split:]) {
				t.Fatal("ignored status", code, split)
			}
		}
	}
	left, right := net.Pipe()
	defer right.Close()
	checked := &checkedResponses{Conn: left}
	defer checked.Close()
	go func() { _, _ = right.Write(frame(121, nil)) }()
	if _, err := io.ReadFull(checked, make([]byte, 64)); !errors.Is(err, target.ErrIncomplete) {
		t.Fatal("driver was allowed to consume a warning as success")
	}
}
