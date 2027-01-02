package sqlcall

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/whynpc9/dbark/internal/catalog"
)

var errValue = errors.New("value outside the comparison contract")

// declare writes the base type of a parameter, a result or a column.
func declare(c catalog.Column) (string, error) {
	size := func(n int) string {
		if n < 0 {
			return "(max)"
		}
		return fmt.Sprintf("(%d)", n)
	}
	switch c.Type {
	case "char", "varchar", "binary", "varbinary":
		return c.Type + size(c.MaxBytes), nil
	case "nchar", "nvarchar":
		if c.MaxBytes > 0 {
			return c.Type + size(c.MaxBytes/2), nil
		}
		return c.Type + size(-1), nil
	case "decimal", "numeric":
		return fmt.Sprintf("%s(%d,%d)", c.Type, c.Precision, c.Scale), nil
	case "time", "datetime2", "datetimeoffset":
		return c.Type + size(c.Scale), nil
	case "tinyint", "smallint", "int", "bigint", "bit", "money", "smallmoney", "real", "float", "uniqueidentifier", "date", "datetime", "smalldatetime":
		return c.Type, nil
	case "timestamp", "rowversion":
		return "binary(8)", nil
	}
	return "", errValue
}

// Assign converts parameter p to the declared type. Text stays Unicode until
// the server itself stores it, so that its own code page decides.
func Assign(c catalog.Column, p string) string {
	typ, _ := declare(c)
	switch c.Type {
	case "char", "varchar", "nchar", "nvarchar":
		return p
	}
	return "CONVERT(" + typ + "," + p + ")"
}

// Project returns a form of x that the driver cannot round or reinterpret.
func Project(c catalog.Column, x string) string {
	switch c.Type {
	case "tinyint", "smallint", "int", "bigint":
		return "CONVERT(bigint," + x + ")"
	case "decimal", "numeric":
		return "CONVERT(varchar(42)," + x + ")"
	case "money", "smallmoney":
		return "CONVERT(varchar(42)," + x + ",2)"
	case "uniqueidentifier":
		return "CONVERT(char(36)," + x + ")"
	case "nchar", "nvarchar":
		return "CONVERT(varbinary(max)," + x + ")"
	case "char", "varchar":
		// An odd byte marks text that its own code page cannot round-trip.
		wide, bytes := "CONVERT(nvarchar(max),"+x+")", "CONVERT(varbinary(max),"+x+")"
		back := "CONVERT(varbinary(max),CONVERT(varchar(max)," + wide + "))"
		return "CASE WHEN " + x + " IS NULL THEN NULL WHEN DATALENGTH(" + bytes + ")<>DATALENGTH(" + back + ") OR " + bytes + "<>" + back +
			" THEN 0x01 ELSE CONVERT(varbinary(max)," + wide + ") END"
	case "real", "float", "bit", "binary", "varbinary", "rowversion", "timestamp":
		return x
	case "date":
		return "CONVERT(varchar(10)," + x + ",23)"
	case "time":
		return "CONVERT(varchar(16),CONVERT(time(7)," + x + "),121)"
	case "datetime":
		// Its ticks are 1/300 s, and all of them differ in milliseconds.
		return "CONVERT(varchar(27),CONVERT(datetime2(7),CONVERT(datetime2(3)," + x + ")),121)"
	case "smalldatetime", "datetime2":
		return "CONVERT(varchar(27),CONVERT(datetime2(7)," + x + "),121)"
	case "datetimeoffset":
		return "CONVERT(varchar(34),CONVERT(datetimeoffset(7)," + x + "),121)"
	}
	return "NULL"
}

var layouts = map[string]string{"date": "2006-01-02", "time": "15:04:05.0000000", "datetime": "2006-01-02 15:04:05.0000000", "smalldatetime": "2006-01-02 15:04:05.0000000",
	"datetime2": "2006-01-02 15:04:05.0000000", "datetimeoffset": "2006-01-02 15:04:05.0000000 -07:00"}

// Bind gives the driver a value without a zone or a precision of its own.
func Bind(c catalog.Column, v any) any {
	// The server would read bytes in its own mixed order.
	if b, ok := v.([]byte); ok && c.Type == "uniqueidentifier" && len(b) == 16 {
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
	}
	t, ok := v.(time.Time)
	if !ok {
		return v
	}
	switch c.Type {
	case "datetime":
		return t.Format("2006-01-02T15:04:05.000")
	case "smalldatetime":
		return t.Format("2006-01-02T15:04:05")
	}
	return t.Format(layouts[c.Type])
}

// Decode reverses Project. It shares no code with the decoder of the target.
func Decode(c catalog.Column, raw any) (any, error) {
	if raw == nil {
		return nil, nil
	}
	switch c.Type {
	case "tinyint", "smallint", "int", "bigint":
		if v, ok := raw.(int64); ok {
			return v, nil
		}
	case "bit":
		if v, ok := raw.(bool); ok {
			return v, nil
		}
	case "real", "float":
		if v, ok := raw.(float64); ok {
			return v, nil
		}
	case "decimal", "numeric", "money", "smallmoney":
		if v, ok := raw.(string); ok {
			return v, nil
		}
	case "uniqueidentifier":
		if s, ok := raw.(string); ok {
			if b, err := hex.DecodeString(strings.ReplaceAll(s, "-", "")); err == nil && len(s) == 36 {
				return b, nil
			}
		}
	case "binary", "varbinary", "rowversion", "timestamp":
		if v, ok := raw.([]byte); ok {
			return append([]byte{}, v...), nil
		}
	case "char", "varchar", "nchar", "nvarchar":
		if v, ok := raw.([]byte); ok {
			return unicodeText(v)
		}
	default:
		s, ok := raw.(string)
		if layout := layouts[c.Type]; ok && layout != "" {
			if t, err := time.Parse(layout, s); err == nil && t.Format(layout) == s {
				return t, nil
			}
		}
	}
	return nil, errValue
}

// unicodeText refuses unpaired surrogates, which have no UTF-8 form.
func unicodeText(b []byte) (string, error) {
	if len(b)%2 != 0 {
		return "", errValue
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	text := string(utf16.Decode(units))
	back := utf16.Encode([]rune(text))
	if len(back) != len(units) {
		return "", errValue
	}
	for i := range back {
		if back[i] != units[i] {
			return "", errValue
		}
	}
	return text, nil
}
