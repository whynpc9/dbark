package plan

import (
	"fmt"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/spool"
)

// PostgresSelect reads each physical relation by itself, including heaps
// that also have children. The caller supplies an already quoted table.
// The two servers render decimals and timestamps under the same ISO, UTC
// session. JSON is preserved lexically. JSONB uses each server's native
// decimal-preserving representation, with exact readback comparison.
func PostgresSelect(table string, columns []catalog.Column, readback bool) string {
	var fields, nulls, lengths, guards []string
	typed := len(columns) > 0 && columns[0].Postgres != nil
	room := spool.MaxFrame - 4
	for _, c := range columns {
		name := "d." + quote(c.Name)
		field := name
		size := ""
		switch c.Type {
		case "int", "smallint", "bigint":
			field += "::bigint"
			room -= 9
		case "boolean":
			room -= 2
		case "uuid":
			field = "encode(uuid_send(" + name + "),'hex')"
			room -= 21
		case "bytea":
			size = name
			// SQL Server binary declarations become BYTEA. Check the
			// approved bound on the server before hex expansion, even
			// if the destination was edited after loading.
			if readback && c.MaxBytes > 0 {
				guards = append(guards, fmt.Sprintf("COALESCE(octet_length(%s),0)<=%d", name, c.MaxBytes))
			}
			field = "encode(" + name + ",'hex')"
		case "date", "numeric", "json", "jsonb", "time", "timestamp", "timestamptz":
			field += "::text"
			size = field
		default:
			size = name
		}
		if typed && size != "" {
			room -= 5
			lengths = append(lengths, "COALESCE(octet_length("+size+"),0)::bigint")
			field = "CASE WHEN g.fits THEN " + field + " END"
		}
		fields = append(fields, field)
		if readback {
			nulls = append(nulls, "CASE WHEN "+name+" IS NULL THEN '1' ELSE '0' END")
		}
	}
	from := " FROM ONLY " + table + " AS d"
	if typed {
		// Guard inside the database before large fields enter the driver.
		// Report an over-budget row, never filter it out. OFFSET 0 keeps
		// the lateral result shared by all guarded projections.
		charge := "0"
		if len(lengths) > 0 {
			charge = strings.Join(lengths, "+")
		}
		guards = append(guards, fmt.Sprintf("(%s)<=%d", charge, room))
		from += " CROSS JOIN LATERAL (SELECT " + strings.Join(guards, " AND ") + " AS fits OFFSET 0) AS g"
		fields = append(fields, "g.fits")
	}
	if readback {
		fields = append(fields, "array_to_string(ARRAY["+strings.Join(nulls, ",")+"],'')")
	}
	return "SELECT " + strings.Join(fields, ",") + from
}
