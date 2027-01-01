package value

import (
	"math"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/catalog"
)

// Type is the logical comparison domain. Width is in bits for integers and
// floats, digits for decimals, bytes for binary, and Unit for text.
type Type struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Width    int    `json:"width"`
	Scale    int    `json:"scale"`
	Nullable bool   `json:"nullable"`
	Unit     string `json:"unit,omitempty"`
}

func Describe(c catalog.Column) (Type, error) {
	if c.Postgres != nil {
		return postgresType(c)
	}
	t := Type{Name: c.Name, Nullable: c.Nullable}
	switch c.Type {
	case "tinyint":
		t.Kind, t.Width = "uint", 8
	case "smallint":
		t.Kind, t.Width = "int", 16
	case "int":
		t.Kind, t.Width = "int", 32
	case "bigint":
		t.Kind, t.Width = "int", 64
	case "bit", "boolean":
		t.Kind, t.Width = "bool", 1
	case "numeric", "decimal", "money", "smallmoney":
		if c.Precision < 1 || c.Precision > 38 || c.Scale < 0 || c.Scale > c.Precision ||
			c.Type == "money" && (c.Precision != 19 || c.Scale != 4) ||
			c.Type == "smallmoney" && (c.Precision != 10 || c.Scale != 4) {
			return Type{}, ErrValue
		}
		t.Kind, t.Width, t.Scale = "decimal", c.Precision, c.Scale
		if c.Type == "money" || c.Type == "smallmoney" {
			t.Kind = c.Type
		}
	case "real":
		t.Kind, t.Width = "float32", 32
	case "float":
		t.Kind, t.Width = "float64", 64
	case "character varying":
		if c.MaxBytes <= 0 || c.MaxBytes%4 != 0 {
			return Type{}, ErrValue
		}
		t.Kind, t.Width, t.Unit = "text", c.MaxBytes/4, "characters"
	case "char", "nchar", "varchar", "nvarchar":
		t.Kind, t.Width, t.Unit = "text", c.MaxBytes, "source_bytes"
		if c.Type == "char" || c.Type == "nchar" {
			t.Kind = "fixed_text"
		}
		if strings.HasPrefix(c.Type, "n") {
			if t.Width%2 != 0 {
				return Type{}, ErrValue
			}
			t.Width, t.Unit = t.Width/2, "utf16_units"
		}
		if t.Width < 1 {
			return Type{}, ErrValue
		}
	case "binary", "varbinary":
		if c.MaxBytes < 1 {
			return Type{}, ErrValue
		}
		t.Kind, t.Width = c.Type, c.MaxBytes
	case "uniqueidentifier":
		t.Kind, t.Width = "uuid", 16
	case "timestamp", "rowversion":
		t.Kind, t.Width = "rowversion", 8
	case "date", "time", "datetime", "smalldatetime", "datetime2", "datetimeoffset", "timestamptz":
		if c.Scale < 0 || c.Scale > 7 || (c.Type == "date" || c.Type == "smalldatetime") && c.Scale != 0 ||
			c.Type == "datetime" && c.Scale != 3 {
			return Type{}, ErrValue
		}
		t.Kind, t.Scale = c.Type, c.Scale
		switch c.Type {
		case "datetime", "smalldatetime", "datetime2":
			t.Kind = "local_datetime"
		case "timestamptz":
			t.Kind = "instant"
		}
	default:
		return Type{}, ErrValue
	}
	return t, nil
}

// Text has already passed the source code-page round trip. Check the target
// character limit and UTF-16 units separately. Additional CHAR padding would
// alter the value, even when a supplementary character fits the source.
func (t Type) text(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	if t.Unit == "utf8_bytes" {
		return len(s) <= t.Width && !strings.ContainsRune(s, 0)
	}
	n := utf8.RuneCountInString(s)
	if n > t.Width || t.Kind == "fixed_text" && n != t.Width {
		return false
	}
	if t.Unit == "utf16_units" {
		units := 0
		for _, r := range s {
			units += utf16.RuneLen(r)
		}
		if units > t.Width {
			return false
		}
	}
	return true
}

func (t Type) temporal(v time.Time) (string, error) {
	if v.Nanosecond()%int(math.Pow10(9-t.Scale)) != 0 {
		return "", ErrValue
	}
	if t.Kind == "time" {
		return v.Format("15:04:05.0000000"), nil
	}
	if v.Year() < 1 || v.Year() > 9999 {
		return "", ErrValue
	}
	const local = "2006-01-02T15:04:05.0000000"
	switch t.Kind {
	case "date":
		if v.Hour() != 0 || v.Minute() != 0 || v.Second() != 0 {
			return "", ErrValue
		}
		return v.Format(time.DateOnly), nil
	case "local_datetime":
		return v.Format(local), nil
	case "instant", "datetimeoffset":
		u := v.UTC()
		if u.Year() < 1 || u.Year() > 9999 {
			return "", ErrValue
		}
		instant := u.Format(local + "Z")
		if t.Kind == "instant" {
			return instant, nil
		}
		_, offset := v.Zone()
		if offset%60 != 0 || offset < -14*3600 || offset > 14*3600 {
			return "", ErrValue
		}
		return instant + v.Format("-07:00"), nil
	}
	return "", ErrValue
}
