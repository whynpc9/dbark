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
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/catalog"
)

const Version = "dbark-canonical-v1"

var ErrValue = errors.New("value outside the comparison contract")

type Hash = [sha256.Size]byte

type column struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Width    int    `json:"width"`
	Scale    int    `json:"scale"`
	Nullable bool   `json:"nullable"`
}

type Encoder struct {
	columns []column
	Schema  Hash
}

// New binds the logical table and ordered comparison types to the mapping
// version. Neither database's physical type names or collation enter the hash.
func New(table, mapping string, columns []catalog.Column) (Encoder, error) {
	if table == "" || mapping == "" || len(columns) == 0 {
		return Encoder{}, ErrValue
	}
	var e Encoder
	for _, c := range columns {
		col := column{Name: c.Name, Nullable: c.Nullable}
		switch c.Type {
		case "tinyint":
			col.Kind, col.Width = "uint", 8
		case "smallint":
			col.Kind, col.Width = "int", 16
		case "int":
			col.Kind, col.Width = "int", 32
		case "bigint":
			col.Kind, col.Width = "int", 64
		case "numeric", "decimal":
			if c.Precision < 1 || c.Precision > 38 || c.Scale < 0 || c.Scale > c.Precision {
				return Encoder{}, ErrValue
			}
			col.Kind, col.Width, col.Scale = "decimal", c.Precision, c.Scale
		case "char", "nchar", "varchar", "nvarchar":
			col.Kind, col.Width = "text", c.MaxBytes
			if c.Type == "char" || c.Type == "nchar" {
				col.Kind = "fixed_text"
			}
			if strings.HasPrefix(c.Type, "n") {
				if col.Width%2 != 0 {
					return Encoder{}, ErrValue
				}
				col.Width /= 2
			}
			if col.Width < 1 {
				return Encoder{}, ErrValue
			}
		default:
			return Encoder{}, ErrValue
		}
		e.columns = append(e.columns, col)
	}
	header, err := json.Marshal(struct {
		Version string   `json:"encoding_version"`
		Table   string   `json:"table_id"`
		Mapping string   `json:"mapping_version"`
		Columns []column `json:"columns"`
	}{Version, table, mapping, e.columns})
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

// Encode frames each field as ordinal, comparison tag, presence, byte
// length and payload. Integer payloads are eight bytes in network order.
func (e Encoder) Encode(row []any) ([]byte, error) {
	if len(row) == 0 || len(row) != len(e.columns) {
		return nil, ErrValue
	}
	out := make([]byte, 0, len(row)*22)
	for i, c := range e.columns {
		out = binary.BigEndian.AppendUint32(out, uint32(i+1))
		var tag byte
		switch c.Kind {
		case "uint":
			tag = 1
		case "int":
			tag = 2
		case "decimal":
			tag = 3
		case "text", "fixed_text":
			tag = 4
		}
		out = append(out, tag)
		if row[i] == nil {
			if !c.Nullable {
				return nil, ErrValue
			}
			out = binary.BigEndian.AppendUint64(append(out, 0), 0)
			continue
		}
		out = append(out, 1)
		switch c.Kind {
		case "int", "uint":
			n, ok := row[i].(int64)
			if !ok || c.Kind == "uint" && (n < 0 || n > math.MaxUint8) ||
				c.Width == 16 && (n < math.MinInt16 || n > math.MaxInt16) ||
				c.Width == 32 && (n < math.MinInt32 || n > math.MaxInt32) {
				return nil, ErrValue
			}
			out = binary.BigEndian.AppendUint64(out, 8)
			out = binary.BigEndian.AppendUint64(out, uint64(n))
		default:
			s, ok := row[i].(string)
			if !ok {
				return nil, ErrValue
			}
			if c.Kind == "decimal" {
				var err error
				s, err = decimal(s, c.Width, c.Scale)
				if err != nil {
					return nil, err
				}
			} else if !utf8.ValidString(s) || utf8.RuneCountInString(s) > c.Width ||
				c.Kind == "fixed_text" && utf8.RuneCountInString(s) != c.Width {
				return nil, ErrValue
			}
			out = binary.BigEndian.AppendUint64(out, uint64(len(s)))
			out = append(out, s...)
		}
	}
	return out, nil
}

func (e Encoder) RowHash(row []any) (Hash, error) {
	data, err := e.Encode(row)
	if err != nil {
		return Hash{}, err
	}
	h := sha256.New()
	h.Write([]byte("dbark-row-v1"))
	h.Write(e.Schema[:])
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(data))))
	h.Write(data)
	var sum Hash
	h.Sum(sum[:0])
	return sum, nil
}
