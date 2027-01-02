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
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/verify"
)

type columnShape struct {
	Name, Type, Nullable    string
	Width, Precision, Scale int
	Hidden                  bool
}

type tableShape struct {
	Columns []columnShape
	Primary []string
	Checks  []string
	Active  bool
	Members []string
}

func quoteColumn(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func (got columnShape) matches(c catalog.Column) bool {
	if got.Name != c.Name || got.Hidden || got.Nullable != "Y" && got.Nullable != "N" ||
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
	observed := make(observations)
	parse := (*structure.Rule).Parse
	if entry.Layout.HasCalls() {
		parse = (*structure.Rule).ParseCalls
	}
	rows, err := m.control.QueryContext(ctx, `SELECT COLUMN_NAME,DATA_TYPE,NULLABLE,
		CASE WHEN DATA_TYPE IN ('BINARY','VARBINARY') THEN DATA_LENGTH ELSE CHAR_LENGTH END,
		COALESCE(DATA_PRECISION,0),COALESCE(DATA_SCALE,0),DATA_DEFAULT,VIRTUAL_COLUMN,HIDDEN_COLUMN
		FROM USER_TAB_COLS WHERE TABLE_NAME=? ORDER BY COLUMN_ID`, o.Name)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var col columnShape
		var def sql.NullString
		var virtual, hidden string
		if err := rows.Scan(&col.Name, &col.Type, &col.Nullable, &col.Width, &col.Precision, &col.Scale, &def, &virtual, &hidden); err != nil {
			return result, err
		}
		col.Hidden = hidden != "NO"
		if def.Valid || virtual != "NO" {
			d := structure.Rule{Kind: structure.Default, Column: col.Name}
			if virtual == "YES" {
				d.Kind = structure.Generated
			}
			if seq := sequenceDefault(entry, col.Name); d.Kind == structure.Default && seq != nil && def.String == seq.SQL() {
				d.Sequence = seq
			} else {
				parse(&d, def.String)
			}
			if virtual != "YES" && virtual != "NO" {
				d.Rejected = "unknown_generation"
			}
			observed.add(col.Name, d)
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

	if err := m.constraints(ctx, o.Name, &live, observed, parse); err != nil {
		return result, err
	}
	if err := m.indexes(ctx, o.Name, observed); err != nil {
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
	for _, d := range observed {
		live.Members = append(live.Members, d.Fingerprint())
	}
	slices.Sort(live.Members)
	if entry.Layout != nil {
		for _, it := range entry.Layout.Items {
			name := it.Name
			if it.Rule.Column != "" {
				name = it.Rule.Column
			}
			key := [2]string{it.Rule.Kind, name}
			member := verify.Member{ObjectID: it.ID, Column: it.Column, Kind: it.Rule.Kind, Expected: it.Rule.Fingerprint()}
			if d, ok := observed[key]; ok {
				member.Observed = d.Fingerprint()
				member.Validated = member.Observed == member.Expected
				delete(observed, key)
			}
			result.Members = append(result.Members, member)
			result.Constraints = result.Constraints && member.Validated
		}
	}
	result.Constraints = result.Constraints && len(observed) == 0
	result.Matches = result.Matches && result.Constraints
	result.Fingerprint, err = artifact.Hash(live)
	return result, err
}
