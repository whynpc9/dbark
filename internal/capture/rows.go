package capture

import (
	"context"
	"database/sql"
	"encoding/binary"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/source"
)

// Row owns all of its values. The basic contract uses only int64, exact
// decimal text, Unicode strings and explicit nil database parameters.
type Row []any

func projection(c catalog.Column) string {
	name := catalog.QuoteSQLServer(c.Name)
	switch c.Type {
	case "numeric", "decimal":
		return "CONVERT(varchar(42)," + name + ")"
	case "nchar", "nvarchar":
		// Decode UTF-16 ourselves to catch unpaired surrogate code units.
		return "CONVERT(varbinary(max)," + name + ")"
	case "char", "varchar":
		// Use the column's own code page. An odd byte makes an inexact
		// round trip fail the same strict UTF-16 check as invalid Unicode.
		wide := "CONVERT(nvarchar(max)," + name + ")"
		original := "CONVERT(varbinary(max)," + name + ")"
		back := "CONVERT(varbinary(max),CONVERT(varchar(max)," + wide + "))"
		return "CASE WHEN " + original + "<>" + back + " THEN 0x01 ELSE CONVERT(varbinary(max)," + wide + ") END"
	}
	return name
}

func readSQL(o plan.Entry, bounds Chunk) (string, []any, int) {
	fields := make([]string, len(o.Columns))
	pk := -1
	for i, c := range o.Columns {
		fields[i] = projection(c)
		if c.Name == o.PrimaryKey[0] {
			pk = i
		}
	}
	key := catalog.QuoteSQLServer(o.PrimaryKey[0])
	q := "SELECT " + strings.Join(fields, ",") + " FROM " + o.Qualified()
	var conditions []string
	var args []any
	if bounds.After != nil {
		conditions = append(conditions, key+"> @lo")
		args = append(args, sql.Named("lo", *bounds.After))
	}
	if bounds.Through != nil {
		conditions = append(conditions, key+"<= @hi")
		args = append(args, sql.Named("hi", *bounds.Through))
	}
	if len(conditions) > 0 {
		q += " WHERE " + strings.Join(conditions, " AND ")
	}
	return q + " ORDER BY " + key + " ASC", args, pk
}

func textValue(b []byte, c catalog.Column) (string, error) {
	if len(b)%2 != 0 {
		return "", ErrValue
	}
	var out strings.Builder
	for len(b) > 0 {
		r := rune(binary.LittleEndian.Uint16(b))
		b = b[2:]
		if utf16.IsSurrogate(r) {
			if len(b) < 2 {
				return "", ErrValue
			}
			r = utf16.DecodeRune(r, rune(binary.LittleEndian.Uint16(b)))
			if r == utf8.RuneError {
				return "", ErrValue
			}
			b = b[2:]
		}
		out.WriteRune(r)
	}
	value := out.String()
	width := c.MaxBytes
	if c.Type == "nchar" || c.Type == "nvarchar" {
		width /= 2
	}
	n := utf8.RuneCountInString(value)
	if n > width || (c.Type == "char" || c.Type == "nchar") && n != width {
		return "", ErrValue
	}
	return value, nil
}

func decimalValue(s string, c catalog.Column) bool {
	whole, fraction, dot := strings.Cut(strings.TrimPrefix(s, "-"), ".")
	if whole == "" || dot != (c.Scale > 0) || len(fraction) != c.Scale ||
		len(strings.TrimLeft(whole, "0")) > c.Precision-c.Scale {
		return false
	}
	for _, ch := range whole + fraction {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

func (r *Reader) decode(o plan.Entry, row Row) (int64, error) {
	caps := r.Profile.Profile.Capabilities
	maxValue := min(r.Limits.MaxValueBytes, caps["max_verified_value_bytes"].VerifiedBytes)
	var size int64
	// Include a conservative allowance for row and column headers on the
	// 16 KiB profile. Large objects are outside the basic table contract.
	storage := int64(64 + len(row)*3)
	for i, c := range o.Columns {
		if row[i] == nil {
			if !c.Nullable {
				return 0, ErrValue
			}
			continue
		}
		var n int64
		switch v := row[i].(type) {
		case int64:
			switch c.Type {
			case "tinyint", "smallint", "int", "bigint":
			default:
				return 0, ErrValue
			}
			n = 8
			storage += 8
		case string:
			if (c.Type != "decimal" && c.Type != "numeric") || !decimalValue(v, c) {
				return 0, ErrValue
			}
			n = int64(len(v))
			storage += 22
		case []byte:
			switch c.Type {
			case "char", "nchar", "varchar", "nvarchar":
			default:
				return 0, ErrValue
			}
			s, err := textValue(v, c)
			if err != nil {
				return 0, err
			}
			row[i] = s
			n = int64(len(s))
			storage += n
		default:
			return 0, ErrValue
		}
		if n > maxValue {
			return 0, ErrLimit
		}
		size += n
	}
	if storage > 8192 || size > caps["max_verified_row_bytes"].VerifiedBytes {
		return 0, ErrLimit
	}
	return size, nil
}

func (r *Reader) Scan(ctx context.Context, o plan.Entry, bounds Chunk, visit func(int64, Row, int64) error) error {
	conn, err := r.pin(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	q, args, pk := readSQL(o, bounds)
	if pk < 0 {
		return ErrValue
	}
	rows, err := conn.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	stream := source.NewStream(rows, len(o.Columns))
	defer stream.Close()
	var previous int64
	seen := false
	for stream.Next(ctx) {
		values, err := stream.Row().Own()
		if err != nil {
			return err
		}
		id, ok := values[pk].(int64)
		if !ok || seen && id <= previous || bounds.After != nil && id <= *bounds.After || bounds.Through != nil && id > *bounds.Through {
			return ErrValue
		}
		previous, seen = id, true
		size, err := r.decode(o, values)
		if err != nil {
			return err
		}
		if err = visit(id, values, size); err != nil {
			return err
		}
	}
	if err = stream.Err(); err != nil {
		return err
	}
	return r.CheckFreeze()
}
