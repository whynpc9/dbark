package value

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
)

// BinaryStream is a one-use, exactly sized binary input for RowHash only.
// Hashing a stream does not imply that a database can read or bind it.
type BinaryStream struct {
	Size   int64
	Reader io.Reader
}

type field struct {
	bytes  []byte
	text   string
	stream io.Reader
	size   int64
}

func (t Type) field(v any, scratch []byte, streaming bool) (field, error) {
	if v == nil && t.Nullable {
		return field{}, nil
	}
	switch t.Kind {
	case "binary", "varbinary", "uuid", "rowversion":
		var f field
		switch b := v.(type) {
		case []byte:
			f.bytes, f.size = b, int64(len(b))
		case BinaryStream:
			if !streaming || b.Reader == nil || t.Kind != "binary" && t.Kind != "varbinary" {
				return field{}, ErrValue
			}
			f.stream, f.size = b.Reader, b.Size
		default:
			return field{}, ErrValue
		}
		if f.size < 0 || f.size > int64(t.Width) || t.Kind != "varbinary" && f.size != int64(t.Width) {
			return field{}, ErrValue
		}
		return f, nil
	case "text", "fixed_text", "json", "jsonb":
		s, ok := v.(string)
		if !ok || !t.text(s) || (t.Kind == "json" || t.Kind == "jsonb") && !json.Valid([]byte(s)) {
			return field{}, ErrValue
		}
		return field{text: s, size: int64(len(s))}, nil
	}
	data, err := t.appendScalar(scratch, v)
	return field{bytes: data, size: int64(len(data))}, err
}

// The length prefix covers the entire canonical row. Retain only references
// to large values and bounded scalar encodings until the size is known.
func (e Encoder) frames(row []any, streaming bool) ([]field, int64, error) {
	if len(row) == 0 || len(row) != len(e.columns) {
		return nil, 0, ErrValue
	}
	parts := make([]field, len(row))
	size := int64(len(row)) * 14
	for i, t := range e.columns {
		f, err := t.field(row[i], nil, streaming)
		if err != nil || f.size > math.MaxInt64-size {
			return nil, 0, ErrValue
		}
		parts[i] = f
		size += f.size
	}
	return parts, size, nil
}

func (e Encoder) RowHash(row []any) (Hash, error) {
	parts, n, err := e.frames(row, true)
	if err != nil {
		return Hash{}, err
	}
	h := sha256.New()
	h.Write([]byte(e.domain))
	h.Write(e.Schema[:])
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(n)))
	if err := e.write(h, row, parts); err != nil {
		return Hash{}, err
	}
	var sum Hash
	h.Sum(sum[:0])
	return sum, nil
}

func (e Encoder) Encode(row []any) ([]byte, error) {
	parts, _, err := e.frames(row, false)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := e.write(&buf, row, parts); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Differences returns zero-based projection indexes. Use exactly the same
// scalar encodings and NULL marker as RowHash, including signed zero, decimal
// scale and timestamp semantics. Borrowed binary inputs are never retained.
func (e Encoder) Differences(a, b []any) ([]int, error) {
	if len(a) != len(e.columns) || len(b) != len(e.columns) {
		return nil, ErrValue
	}
	var out []int
	for i, t := range e.columns {
		x, err := t.field(a[i], nil, false)
		if err != nil {
			return nil, err
		}
		y, err := t.field(b[i], nil, false)
		if err != nil {
			return nil, err
		}
		if (a[i] == nil) != (b[i] == nil) || x.text != y.text || !bytes.Equal(x.bytes, y.bytes) {
			out = append(out, i)
		}
	}
	return out, nil
}

// Both sinks are in-memory and infallible. There is one field header per
// column, independent of how many reads are needed to consume the value.
func (e Encoder) write(dst io.Writer, row []any, parts []field) error {
	var header [14]byte
	var scratch []byte
	for i, p := range parts {
		binary.BigEndian.PutUint32(header[:4], uint32(i+1))
		header[4], header[5] = tags[e.columns[i].Kind], 0
		if row[i] != nil {
			header[5] = 1
		}
		binary.BigEndian.PutUint64(header[6:], uint64(p.size))
		if _, err := dst.Write(header[:]); err != nil {
			return err
		}
		switch {
		case p.stream != nil:
			if scratch == nil {
				scratch = make([]byte, 32<<10)
			}
			if err := p.copyTo(dst, scratch); err != nil {
				return err
			}
		case p.text != "":
			for len(p.text) > 0 {
				n := min(len(p.text), 32<<10)
				if _, err := io.WriteString(dst, p.text[:n]); err != nil {
					return err
				}
				p.text = p.text[n:]
			}
		case len(p.bytes) > 0:
			if _, err := dst.Write(p.bytes); err != nil {
				return err
			}
		}
	}
	return nil
}

// Require EOF even when the last read supplied exactly the declared size.
// CopyN alone can hide excess data or a simultaneous terminal read error.
func (p field) copyTo(dst io.Writer, scratch []byte) error {
	for empty := 0; empty < 100; {
		buf := scratch[:min(int64(len(scratch)), p.size+1)]
		n, err := p.stream.Read(buf)
		if n < 0 || n > len(buf) || int64(n) > p.size {
			return ErrValue
		}
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			p.size -= int64(n)
			empty = 0
		} else {
			empty++
		}
		if err == io.EOF {
			if p.size != 0 {
				return ErrValue
			}
			return nil
		}
		if err != nil {
			return err
		}
	}
	return io.ErrNoProgress
}
