// Package spool provides authenticated, bounded storage for immutable
// migration files. Every operation uses names derived from the contract.
package spool

import (
	"bufio"
	"context"
	"crypto/cipher"
	"encoding/binary"
	"io"

	"github.com/whynpc9/dbark/internal/artifact"
)

// A stream is a sequence of bounded AES-GCM records and an authenticated
// empty end record. NewGCMWithRandomNonce prepends a fresh nonce per record.
// Binding the file and record position prevents reordering or splicing.
const (
	magic      = "DBARKP01"
	pageBytes  = 64 << 10
	nonceBytes = 12
	maxRecords = 1<<32 - 1
)

type audit struct {
	ctx    context.Context
	seen   map[[nonceBytes]byte]struct{}
	window int64
	skip   int64
	count  int64
}

func newAudit(ctx context.Context, window int64) *audit {
	return &audit{ctx: ctx, seen: make(map[[nonceBytes]byte]struct{}), window: window}
}

// Each pass retains one consecutive window of nonces and compares every
// later record against it. A duplicate is detected on the pass containing
// its first occurrence, including when the two records span different files.
func (a *audit) add(sealed []byte) error {
	if a == nil {
		return nil
	}
	if err := a.ctx.Err(); err != nil {
		return err
	}
	if a.count >= maxRecords {
		return ErrLimit
	}
	a.count++
	if a.count <= a.skip {
		return nil
	}
	k := [nonceBytes]byte(sealed[:nonceBytes])
	if _, exists := a.seen[k]; exists {
		return artifact.ErrInvalid
	}
	if int64(len(a.seen)) < a.window {
		a.seen[k] = struct{}{}
	}
	return nil
}

func (a *audit) advance() bool {
	a.skip += int64(len(a.seen))
	if a.skip >= a.count {
		return false
	}
	clear(a.seen)
	a.count = 0
	return true
}

type records struct {
	key    cipher.AEAD
	domain []byte
	index  uint64
}

func (r *records) next() []byte {
	data := binary.BigEndian.AppendUint64(r.domain, r.index)
	r.index++
	return data
}

type encoder struct {
	records
	dst io.Writer
}

func writeAll(dst io.Writer, data []byte) error {
	n, err := dst.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	return err
}

func (e *encoder) put(b []byte) error {
	sealed := e.key.Seal(nil, nil, b, e.next())
	if err := writeAll(e.dst, binary.BigEndian.AppendUint32(nil, uint32(len(sealed)))); err != nil {
		return err
	}
	return writeAll(e.dst, sealed)
}

func (e *encoder) Write(b []byte) (int, error) {
	total := 0
	for len(b) > 0 {
		n := min(len(b), pageBytes)
		if err := e.put(b[:n]); err != nil {
			return total, err
		}
		b, total = b[n:], total+n
	}
	return total, nil
}

func (r records) encode(dst io.Writer, emit func(io.Writer) error) error {
	e := &encoder{records: r, dst: dst}
	buf := bufio.NewWriterSize(e, pageBytes)
	if err := emit(buf); err != nil {
		return err
	}
	if err := buf.Flush(); err != nil {
		return err
	}
	return e.put(nil)
}

type decoder struct {
	records
	src   io.Reader
	audit *audit
	page  []byte
	done  bool
}

func (d *decoder) Read(b []byte) (int, error) {
	if d.done {
		return 0, io.EOF
	}
	if len(d.page) == 0 {
		var prefix [4]byte
		if _, err := io.ReadFull(d.src, prefix[:]); err != nil {
			return 0, artifact.ErrInvalid
		}
		size := int64(binary.BigEndian.Uint32(prefix[:]))
		if size < int64(d.key.Overhead()) || size > pageBytes+int64(d.key.Overhead()) {
			return 0, artifact.ErrInvalid
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(d.src, data); err != nil {
			return 0, artifact.ErrInvalid
		}
		if err := d.audit.add(data); err != nil {
			return 0, err
		}
		plain, err := d.key.Open(data[:0], nil, data, d.next())
		if err != nil {
			return 0, artifact.ErrInvalid
		}
		if len(plain) == 0 {
			var extra [1]byte
			if n, err := d.src.Read(extra[:]); n != 0 || err != io.EOF {
				return 0, artifact.ErrInvalid
			}
			d.done = true
			return 0, io.EOF
		}
		d.page = plain
	}
	n := copy(b, d.page)
	d.page = d.page[n:]
	return n, nil
}
