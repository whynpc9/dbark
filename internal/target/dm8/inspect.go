//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/verify"
)

type columnShape struct {
	Name, Type, Nullable    string
	Width, Precision, Scale int
	HasDefault              int
}

type tableShape struct {
	Columns []columnShape
	Primary []string
	Checks  []string
	Active  bool
}

func quoteColumn(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func (got columnShape) matches(c catalog.Column) bool {
	if got.Name != c.Name || got.HasDefault != 0 || got.Nullable != "Y" && got.Nullable != "N" ||
		(got.Nullable == "Y") != c.Nullable {
		return false
	}
	want := strings.ToUpper(c.Type)
	switch c.Type {
	case "tinyint":
		want = "SMALLINT"
	case "numeric", "decimal", "money", "smallmoney":
		want = "DECIMAL"
		if got.Precision != c.Precision || got.Scale != c.Scale {
			return false
		}
	case "float", "real":
		want = "DOUBLE PRECISION"
	case "uniqueidentifier":
		return got.Type == "BINARY" && got.Width == 16
	case "timestamp", "rowversion":
		return got.Type == "BINARY" && got.Width == 8
	case "binary", "varbinary":
		return got.Type == want && got.Width == c.MaxBytes
	case "time":
		return got.Type == "TIME" && got.Scale == min(c.Scale, 6)
	case "datetime", "smalldatetime", "datetime2":
		return got.Type == "TIMESTAMP" && got.Scale == c.Scale
	case "datetimeoffset":
		return got.Type == "DATETIME WITH TIME ZONE" && got.Scale == c.Scale
	case "varchar", "nvarchar", "char", "nchar":
		want = strings.TrimPrefix(want, "N")
		length := c.MaxBytes
		if c.Type[0] == 'n' {
			length /= 2
		}
		// For the verified native-mode DM8 build the catalog distinguishes
		// character semantics using scale 7 (VARCHAR) and 8 (CHAR).
		if got.Width != length || want == "VARCHAR" && got.Scale != 7 || want == "CHAR" && got.Scale != 8 {
			return false
		}
	}
	return got.Type == want
}

// Read the live catalog after CREATE and on both sides of the verification
// window. Hash what was observed, independently of the approved source shape.
func (m *migration) inspectTable(ctx context.Context, entry plan.Entry) (verify.TargetShape, error) {
	o := entry.Physical()
	var result verify.TargetShape
	err := m.control.QueryRowContext(ctx, `SELECT OBJECT_ID FROM USER_OBJECTS
		WHERE OBJECT_NAME=? AND OBJECT_TYPE='TABLE' AND STATUS='VALID'`, o.Name).Scan(&result.PhysicalID)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	var live tableShape
	rows, err := m.control.QueryContext(ctx, `SELECT COLUMN_NAME,DATA_TYPE,NULLABLE,
		CASE WHEN DATA_TYPE IN ('BINARY','VARBINARY') THEN DATA_LENGTH ELSE CHAR_LENGTH END,
		COALESCE(DATA_PRECISION,0),COALESCE(DATA_SCALE,0),CASE WHEN DATA_DEFAULT IS NULL THEN 0 ELSE 1 END
		FROM USER_TAB_COLUMNS WHERE TABLE_NAME=? ORDER BY COLUMN_ID`, o.Name)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var col columnShape
		if err := rows.Scan(&col.Name, &col.Type, &col.Nullable, &col.Width, &col.Precision, &col.Scale, &col.HasDefault); err != nil {
			return result, err
		}
		live.Columns = append(live.Columns, col)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	if err := rows.Close(); err != nil {
		return result, err
	}
	result.Matches = slices.EqualFunc(live.Columns, o.Columns, columnShape.matches)

	rows, err = m.control.QueryContext(ctx, `SELECT C.CONSTRAINT_TYPE, C.SEARCH_CONDITION, C.STATUS, C.VALIDATED,
		C.DEFERRABLE, C.DEFERRED, CC.COLUMN_NAME FROM USER_CONSTRAINTS C
		LEFT JOIN USER_CONS_COLUMNS CC ON CC.CONSTRAINT_NAME=C.CONSTRAINT_NAME AND CC.TABLE_NAME=C.TABLE_NAME
		WHERE C.TABLE_NAME=?`, o.Name)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	live.Active = true
	for rows.Next() {
		var kind, state, validated, deferrable, deferred string
		var expr, column sql.NullString
		if err := rows.Scan(&kind, &expr, &state, &validated, &deferrable, &deferred, &column); err != nil {
			return result, err
		}
		if state != "ENABLED" || validated != "VALIDATED" || deferrable != "NOT DEFERRABLE" || deferred != "IMMEDIATE" {
			live.Active = false
		}
		switch kind {
		case "P":
			live.Primary = append(live.Primary, column.String)
		case "C":
			live.Checks = append(live.Checks, expr.String)
		default:
			live.Active = false
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	var expected []string
	for _, c := range o.Columns {
		if c.Type == "tinyint" {
			expected = append(expected, quoteColumn(c.Name)+" BETWEEN 0 AND 255")
		}
	}
	slices.Sort(expected)
	slices.Sort(live.Checks)
	result.Constraints = live.Active && slices.Equal(o.PrimaryKey, live.Primary) && slices.Equal(expected, live.Checks)
	result.Fingerprint, err = artifact.Hash(live)
	return result, err
}
