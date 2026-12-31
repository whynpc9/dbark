// Package value encodes the common logical projection on both sides of a
// migration. It never reads SQL or applies a second conversion to target data.
package value

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
)

const LegacyVersion = "dbark-canonical-v1"
const Version = "dbark-canonical-v2"

var ErrValue = errors.New("value outside the comparison contract")

type Hash = [sha256.Size]byte

type Encoder struct {
	columns []Type
	domain  string
	Schema  Hash
}

// New binds the logical table and ordered comparison types to the mapping
// version. Neither database's physical type names or collation enter the hash.
func New(table, mapping string, columns []catalog.Column) (Encoder, error) {
	return NewVersion(Version, table, mapping, columns)
}

// NewVersion retains v1 only for its original logical types. A resumed
// migration must use the encoding that belongs to its approved rules.
func NewVersion(version, table, mapping string, columns []catalog.Column) (Encoder, error) {
	if table == "" || mapping == "" || len(columns) == 0 || version != Version && version != LegacyVersion {
		return Encoder{}, ErrValue
	}
	e := Encoder{domain: "dbark-row-v2"}
	for _, c := range columns {
		col, err := Describe(c)
		if err != nil {
			return Encoder{}, err
		}
		if version == LegacyVersion {
			switch col.Kind {
			case "uint", "int", "decimal", "text", "fixed_text":
			default:
				return Encoder{}, ErrValue
			}
			col.Unit = ""
			e.domain = "dbark-row-v1"
		}
		e.columns = append(e.columns, col)
	}
	header, err := json.Marshal(struct {
		Version string `json:"encoding_version"`
		Table   string `json:"table_id"`
		Mapping string `json:"mapping_version"`
		Columns []Type `json:"columns"`
	}{version, table, mapping, e.columns})
	if err != nil {
		return Encoder{}, err
	}
	e.Schema = sha256.Sum256(header)
	return e, nil
}

// decimal returns strict column-scale text. Never round discarded digits.
func decimal(s string, precision, scale int) (string, error) {
	body, neg := strings.CutPrefix(s, "-")
	whole, fraction, dot := strings.Cut(body, ".")
	if whole == "" || dot && fraction == "" {
		return "", ErrValue
	}
	for _, c := range whole + fraction {
		if c < '0' || c > '9' {
			return "", ErrValue
		}
	}
	whole = strings.TrimLeft(whole, "0")
	fraction = strings.TrimRight(fraction, "0")
	if len(whole) > precision-scale || len(fraction) > scale {
		return "", ErrValue
	}
	if whole == "" {
		whole = "0"
	}
	if neg && (whole != "0" || fraction != "") {
		whole = "-" + whole
	}
	if scale == 0 {
		return whole, nil
	}
	return whole + "." + fraction + strings.Repeat("0", scale-len(fraction)), nil
}

func (e Encoder) RowHash(row []any) (Hash, error) {
	data, err := e.Encode(row)
	if err != nil {
		return Hash{}, err
	}
	h := sha256.New()
	h.Write([]byte(e.domain))
	h.Write(e.Schema[:])
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(data))))
	h.Write(data)
	var sum Hash
	h.Sum(sum[:0])
	return sum, nil
}

// The tag is part of the wire format. Declaration details, including fixed
// widths and decimal scales, are also bound by the schema digest.
var tags = map[string]byte{
	"uint": 1, "int": 2, "decimal": 3, "money": 3, "smallmoney": 3, "text": 4, "fixed_text": 4,
	"bool": 5, "float32": 6, "float64": 7, "binary": 8, "varbinary": 8, "uuid": 9, "rowversion": 10,
	"date": 11, "time": 12, "local_datetime": 13, "instant": 14, "datetimeoffset": 15,
}

// Encode frames each field as ordinal, tag, presence, length and payload.
// Integer and IEEE payloads are in network order. NULL has no payload.
func (e Encoder) Encode(row []any) ([]byte, error) {
	if len(row) == 0 || len(row) != len(e.columns) {
		return nil, ErrValue
	}
	out := make([]byte, 0, len(row)*22)
	for i, t := range e.columns {
		out = binary.BigEndian.AppendUint32(out, uint32(i+1))
		out = append(out, tags[t.Kind])
		if row[i] == nil {
			if !t.Nullable {
				return nil, ErrValue
			}
			out = binary.BigEndian.AppendUint64(append(out, 0), 0)
			continue
		}
		out = binary.BigEndian.AppendUint64(append(out, 1), 0)
		start := len(out)
		var err error
		out, err = t.appendPayload(out, row[i])
		if err != nil {
			return nil, err
		}
		binary.BigEndian.PutUint64(out[start-8:start], uint64(len(out)-start))
	}
	return out, nil
}

// Check applies the same domain checks during preflight and comparison.
func (t Type) Check(v any) error {
	if v == nil && t.Nullable {
		return nil
	}
	var scratch [64]byte
	_, err := t.appendPayload(scratch[:0], v)
	return err
}

func (t Type) appendPayload(out []byte, v any) ([]byte, error) {
	switch t.Kind {
	case "int", "uint":
		n, ok := v.(int64)
		if !ok || t.Kind == "uint" && (n < 0 || n > math.MaxUint8) ||
			t.Width == 16 && (n < math.MinInt16 || n > math.MaxInt16) ||
			t.Width == 32 && (n < math.MinInt32 || n > math.MaxInt32) {
			return nil, ErrValue
		}
		return binary.BigEndian.AppendUint64(out, uint64(n)), nil
	case "bool":
		b, ok := v.(bool)
		if !ok {
			return nil, ErrValue
		}
		if b {
			return append(out, 1), nil
		}
		return append(out, 0), nil
	case "float32", "float64":
		// Coalesce NaN signs/payloads to one quiet NaN per width. Preserve
		// both infinity signs and signed zero. Never round a wider value.
		f, ok := v.(float64)
		if !ok {
			return nil, ErrValue
		}
		if t.Width == 32 {
			bits := math.Float32bits(float32(f))
			if math.IsNaN(f) {
				bits = 0x7fc00000
			} else if float64(float32(f)) != f {
				return nil, ErrValue
			}
			return binary.BigEndian.AppendUint32(out, bits), nil
		}
		bits := math.Float64bits(f)
		if math.IsNaN(f) {
			bits = 0x7ff8000000000000
		}
		return binary.BigEndian.AppendUint64(out, bits), nil
	case "binary", "varbinary", "uuid", "rowversion":
		b, ok := v.([]byte)
		if !ok || len(b) > t.Width || t.Kind != "varbinary" && len(b) != t.Width {
			return nil, ErrValue
		}
		return append(out, b...), nil
	case "decimal", "money", "smallmoney":
		s, ok := v.(string)
		if !ok {
			return nil, ErrValue
		}
		s, err := decimal(s, t.Width, t.Scale)
		if err != nil || !t.inMoneyRange(s) {
			return nil, ErrValue
		}
		return append(out, s...), nil
	case "text", "fixed_text":
		s, ok := v.(string)
		if !ok || !t.text(s) {
			return nil, ErrValue
		}
		return append(out, s...), nil
	default:
		v, ok := v.(time.Time)
		if !ok {
			return nil, ErrValue
		}
		s, err := t.temporal(v)
		if err != nil {
			return nil, err
		}
		return append(out, s...), nil
	}
}

// Canonical decimal text has no redundant sign or leading zeroes and
// exactly four fractional digits for SQL Server's scaled integers.
func (t Type) inMoneyRange(s string) bool {
	abs, neg := strings.CutPrefix(s, "-")
	var limit string
	switch t.Kind {
	case "money":
		limit = "922337203685477.5807"
		if neg {
			limit = "922337203685477.5808"
		}
	case "smallmoney":
		limit = "214748.3647"
		if neg {
			limit = "214748.3648"
		}
	default:
		return true
	}
	return len(abs) < len(limit) || len(abs) == len(limit) && abs <= limit
}
