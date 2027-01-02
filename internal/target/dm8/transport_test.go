//go:build dm8

package dm8

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"sync/atomic"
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
	for _, code := range []int32{1, nullsIgnored, 121, compiledWithErrors, 345, -7036} {
		for split := 0; split < 64; split++ {
			var c checkedResponses
			b := frame(code, []byte("synthetic"))
			if !c.accept(b[:split]) || c.accept(b[split:]) {
				t.Fatal("ignored status", code, split)
			}
		}
	}
	// A program session keeps the compilation warning and nothing else.
	c := checkedResponses{compile: new(atomic.Bool), refused: new(atomic.Int32)}
	if !c.accept(frame(0, nil)) || c.compile.Load() || !c.accept(frame(compiledWithErrors, nil)) || !c.compile.Load() || !c.accept(frame(nullsIgnored, nil)) || c.refused.Load() != 0 ||
		c.accept(frame(121, nil)) || c.refused.Load() != 121 {
		t.Fatal("wrong warning on a program session")
	}
	// Only an empty answer to a fetch from the reported total ends the rows.
	message := func(command uint16, code int32, position uint64, data []byte) []byte {
		b := frame(code, data)
		binary.LittleEndian.PutUint16(b[4:6], command)
		binary.LittleEndian.PutUint64(b[20:28], position)
		return b
	}
	for _, tc := range []struct {
		name     string
		request  []byte
		response []byte
		want     bool
	}{
		{"end of rows", message(fetchRows, 0, 100, nil), message(187, -7036, 100, nil), true},
		{"after a statement with a body", slices.Concat(message(5, 0, 1, []byte("SELECT")), message(fetchRows, 0, 100, nil)), message(187, -7036, 100, nil), true},
		{"rows remain", message(fetchRows, 0, 100, nil), message(187, -7036, 101, nil), false},
		{"rows disappeared", message(fetchRows, 0, 100, nil), message(187, -7036, 99, nil), false},
		{"unexpected data", message(fetchRows, 0, 100, nil), message(187, -7036, 100, []byte("x")), false},
		{"not a fetch", message(5, 0, 100, nil), message(187, -7036, 100, nil), false},
		{"fetch was not the last request", slices.Concat(message(fetchRows, 0, 100, nil), message(5, 0, 100, nil)), message(187, -7036, 100, nil), false},
		{"warning on a fetch", message(fetchRows, 0, 100, nil), message(187, 121, 100, nil), false},
	} {
		for split := range tc.request {
			var c checkedResponses
			always := func() bool { return true }
			if !c.request.accept(tc.request[:split], always) || !c.request.accept(tc.request[split:], always) {
				t.Fatal("rejected request", tc.name)
			}
			if c.accept(tc.response) != tc.want {
				t.Fatal("wrong end of rows", tc.name, split)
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
