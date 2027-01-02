//go:build dm8

package dm8

import (
	"database/sql"
	"strings"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
)

// A native result set is already materialized by the procedure. In contrast
// to table reads, there is no way to ask for a lossless CAST afterwards.
func programColumn(m *sql.ColumnType) (difftest.ResultColumn, error) {
	c := catalog.Column{Type: strings.ToLower(m.DatabaseTypeName())}
	switch c.Type {
	case "int", "bigint", "smallint", "tinyint", "bit", "real":
	case "integer":
		c.Type = "int"
	case "double":
		c.Type = "float"
	case "dec", "decimal", "numeric":
		p, s, ok := m.DecimalSize()
		if !ok {
			return difftest.ResultColumn{}, difftest.ErrObservation
		}
		c.Type, c.Precision, c.Scale = "decimal", int(p), int(s)
	case "varchar", "char", "varbinary", "binary":
		n, ok := m.Length()
		if !ok || n < 1 || n > 8000 {
			return difftest.ResultColumn{}, difftest.ErrObservation
		}
		c.MaxBytes = int(n)
	default:
		return difftest.ResultColumn{}, difftest.ErrObservation
	}
	return difftest.ResultColumn{Column: c, Decode: func(raw any) (any, error) {
		switch v := raw.(type) {
		case int8:
			if c.Type == "bit" && (v == 0 || v == 1) {
				return v == 1, nil
			}
			if c.Type == "tinyint" {
				return int64(v), nil
			}
		case int16:
			if c.Type == "smallint" {
				return int64(v), nil
			}
		case int32:
			if c.Type == "int" {
				return int64(v), nil
			}
		case int64:
			if c.Type == "bigint" {
				return v, nil
			}
		case float32:
			if c.Type == "real" {
				return float64(v), nil
			}
		case float64:
			if c.Type == "float" {
				return v, nil
			}
		case string:
			if (c.Type == "varchar" || c.Type == "char" || c.Type == "decimal") && utf8.ValidString(v) && !strings.ContainsRune(v, utf8.RuneError) {
				return v, nil
			}
		case []byte:
			if c.Type == "binary" || c.Type == "varbinary" {
				return v, nil
			}
		}
		return nil, difftest.ErrObservation
	}}, nil
}
