package twin

import (
	"database/sql"
	"strings"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/sqlcall"
)

// Procedure result columns cannot be wrapped in project(). Use only native
// driver types whose precision and comparison domain can be established.
func resultColumn(m *sql.ColumnType) (difftest.ResultColumn, error) {
	c := catalog.Column{Type: strings.ToLower(m.DatabaseTypeName())}
	switch c.Type {
	case "int", "bigint", "smallint", "tinyint", "bit", "real", "float":
	case "decimal", "numeric":
		p, s, ok := m.DecimalSize()
		if !ok {
			return difftest.ResultColumn{}, difftest.ErrObservation
		}
		c.Precision, c.Scale = int(p), int(s)
	case "varchar", "char", "varbinary", "binary":
		n, ok := m.Length()
		if !ok || n < 1 || n > 8000 {
			return difftest.ResultColumn{}, difftest.ErrObservation
		}
		c.MaxBytes = int(n)
	default:
		return difftest.ResultColumn{}, difftest.ErrObservation
	}
	return difftest.ResultColumn{Column: c, Decode: func(v any) (any, error) {
		switch c.Type {
		case "decimal", "numeric":
			if b, ok := v.([]byte); ok {
				return string(b), nil
			}
			return nil, difftest.ErrObservation
		case "varchar", "char":
			if s, ok := v.(string); ok && utf8.ValidString(s) && !strings.ContainsRune(s, utf8.RuneError) {
				return s, nil
			}
			return nil, difftest.ErrObservation
		}
		return sqlcall.Decode(c, v)
	}}, nil
}
