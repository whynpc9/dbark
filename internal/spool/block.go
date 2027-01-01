package spool

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"time"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/artifact"
)

// Version 1 stores the owned, typed original row. Text is UTF-8, decimals
// keep their exact spelling and civil times retain precision and offset.
// Apply runs the approved projections and value checks again.
type Block struct {
	Format   int    `json:"format_version"`
	Encoding string `json:"encoding_version"`
	Table    string `json:"table_id"`
	Contract string `json:"column_contract_hash"`
	Number   int    `json:"block_number"`
	Rows     int64  `json:"rows"`
	Columns  int    `json:"columns"`
}

const (
	blockMagic = "DBARKD01"
	// MaxFrame bounds a length-prefixed original row in the v1 spool.
	MaxFrame   = 1 << 20
	maxFrame   = MaxFrame
	maxBlock   = 1 << 30
	maxColumns = 4096
)

func (b Block) header() ([]byte, error) {
	if b.Format != Version || b.Rows < 0 || b.Columns < 1 || b.Columns > maxColumns ||
		b.Number < 0 || b.Encoding == "" || len(b.Table) != 64 || len(b.Contract) != 64 {
		return nil, artifact.ErrInvalid
	}
	data, err := json.Marshal(b)
	if err != nil || len(data) > 4096 {
		return nil, artifact.ErrInvalid
	}
	return append(binary.BigEndian.AppendUint32([]byte(blockMagic), uint32(len(data))), data...), nil
}

const (
	nullCell byte = iota
	intCell
	boolCell
	floatCell
	textCell
	binaryCell
	timeCell
)

func appendCell(frame []byte, v any) ([]byte, error) {
	var data []byte
	var tag byte
	switch x := v.(type) {
	case nil:
		return append(frame, nullCell), nil
	case int64:
		return binary.BigEndian.AppendUint64(append(frame, intCell), uint64(x)), nil
	case bool:
		if x {
			return append(frame, boolCell, 1), nil
		}
		return append(frame, boolCell, 0), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, artifact.ErrInvalid
		}
		return binary.BigEndian.AppendUint64(append(frame, floatCell), math.Float64bits(x)), nil
	case string:
		if len(x) > maxFrame || !utf8.ValidString(x) {
			return nil, artifact.ErrInvalid
		}
		tag, data = textCell, []byte(x)
	case []byte:
		tag, data = binaryCell, x
	case time.Time:
		raw, err := x.MarshalBinary()
		if err != nil {
			return nil, artifact.ErrInvalid
		}
		tag, data = timeCell, raw
	default:
		return nil, artifact.ErrInvalid
	}
	if len(data) > maxFrame-5-len(frame) {
		return nil, ErrLimit
	}
	return append(binary.BigEndian.AppendUint32(append(frame, tag), uint32(len(data))), data...), nil
}

func readCell(src *bytes.Buffer, maxValue int64) (any, error) {
	tag, err := src.ReadByte()
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	switch tag {
	case nullCell:
		return nil, nil
	case boolCell:
		b, err := src.ReadByte()
		if err != nil || b > 1 {
			return nil, artifact.ErrInvalid
		}
		return b == 1, nil
	case intCell, floatCell:
		if src.Len() < 8 {
			return nil, artifact.ErrInvalid
		}
		bits := binary.BigEndian.Uint64(src.Next(8))
		if tag == intCell {
			return int64(bits), nil
		}
		f := math.Float64frombits(bits)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, artifact.ErrInvalid
		}
		return f, nil
	case textCell, binaryCell, timeCell:
		if src.Len() < 4 {
			return nil, artifact.ErrInvalid
		}
		n := int64(binary.BigEndian.Uint32(src.Next(4)))
		if n > int64(src.Len()) {
			return nil, artifact.ErrInvalid
		}
		if n > maxValue {
			return nil, ErrLimit
		}
		b := src.Next(int(n))
		switch tag {
		case textCell:
			if !utf8.Valid(b) {
				return nil, artifact.ErrInvalid
			}
			return string(b), nil
		case binaryCell:
			// Own this field without retaining the complete row frame.
			return append([]byte{}, b...), nil
		case timeCell:
			var t time.Time
			if t.UnmarshalBinary(b) != nil {
				return nil, artifact.ErrInvalid
			}
			return t, nil
		}
	}
	return nil, artifact.ErrInvalid
}

// Encode writes exactly one independent gzip member and a SHA-256 footer
// over the uncompressed contract, length-prefixed rows and final count.
func (b Block) Encode(dst io.Writer, produce func(func([]any) error) error) error {
	header, err := b.header()
	if err != nil {
		return err
	}
	compressed := gzip.NewWriter(dst)
	h := sha256.New()
	out := &quota{dst: io.MultiWriter(compressed, h), left: maxBlock - sha256.Size}
	if err := writeAll(out, header); err != nil {
		return err
	}
	var count int64
	err = produce(func(row []any) error {
		if count >= b.Rows || len(row) != b.Columns {
			return artifact.ErrInvalid
		}
		frame := make([]byte, 4, 4+len(row)*9)
		for _, v := range row {
			var err error
			frame, err = appendCell(frame, v)
			if err != nil {
				return err
			}
		}
		if len(frame)-4 > maxFrame {
			return ErrLimit
		}
		binary.BigEndian.PutUint32(frame, uint32(len(frame)-4))
		count++
		return writeAll(out, frame)
	})
	if err != nil {
		return err
	}
	if count != b.Rows {
		return artifact.ErrInvalid
	}
	if err := writeAll(out, binary.BigEndian.AppendUint64(nil, uint64(count))); err != nil {
		return err
	}
	if err := writeAll(compressed, h.Sum(nil)); err != nil {
		return err
	}
	return compressed.Close()
}

// Decode trusts only the expected plan/manifest for the number of rows,
// fields and header size. It never drains arbitrary decompressed padding.
func (b Block) Decode(src io.Reader, maxRow, maxValue int64, visit func([]any) error) error {
	header, err := b.header()
	if err != nil {
		return err
	}
	raw := bufio.NewReader(src)
	z, err := gzip.NewReader(raw)
	if err != nil {
		return artifact.ErrInvalid
	}
	defer z.Close()
	z.Multistream(false)
	h := sha256.New()
	in := io.TeeReader(io.LimitReader(z, maxBlock-sha256.Size), h)
	got := make([]byte, len(header))
	if _, err = io.ReadFull(in, got); err != nil || !bytes.Equal(header, got) {
		return artifact.ErrInvalid
	}
	for i := int64(0); i < b.Rows; i++ {
		var size [4]byte
		if _, err := io.ReadFull(in, size[:]); err != nil {
			return artifact.ErrInvalid
		}
		n := int64(binary.BigEndian.Uint32(size[:]))
		if n < int64(b.Columns) || n > min(maxRow, maxFrame) {
			return artifact.ErrInvalid
		}
		frame := make([]byte, n)
		if _, err := io.ReadFull(in, frame); err != nil {
			return artifact.ErrInvalid
		}
		data := bytes.NewBuffer(frame)
		row := make([]any, b.Columns)
		for j := range row {
			row[j], err = readCell(data, maxValue)
			if err != nil {
				return err
			}
		}
		if data.Len() != 0 {
			return artifact.ErrInvalid
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	var count [8]byte
	var checksum [sha256.Size]byte
	if _, err := io.ReadFull(in, count[:]); err != nil || binary.BigEndian.Uint64(count[:]) != uint64(b.Rows) {
		return artifact.ErrInvalid
	}
	if _, err := io.ReadFull(z, checksum[:]); err != nil || !bytes.Equal(h.Sum(nil), checksum[:]) {
		return artifact.ErrInvalid
	}
	if n, err := z.Read(count[:1]); n != 0 || err != io.EOF {
		return artifact.ErrInvalid
	}
	if _, err := raw.ReadByte(); err != io.EOF {
		return artifact.ErrInvalid
	}
	return nil
}
