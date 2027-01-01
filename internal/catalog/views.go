package catalog

import (
	"context"
	"database/sql"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// Read the module with its creation settings. A digest different from the
// earlier catalog pass means this is not a single trustworthy inventory.
func (s *Snapshot) views(ctx context.Context, conn *sql.Conn, inScope map[int]int) error {
	err := each(ctx, conn, `SELECT v.object_id,m.uses_ansi_nulls,m.uses_quoted_identifier,
  LOWER(CONVERT(varchar(64),HASHBYTES('SHA2_256',m.definition),2)),
  CASE WHEN DATALENGTH(m.definition)<=2097152 THEN m.definition END
  FROM sys.views v JOIN sys.sql_modules m ON m.object_id=v.object_id
  WHERE v.is_ms_shipped=0 AND m.definition IS NOT NULL`, func(rows *sql.Rows) error {
		var id int
		var ansi, quoted bool
		var digest string
		var definition sql.NullString
		if err := rows.Scan(&id, &ansi, &quoted, &digest, &definition); err != nil {
			return err
		}
		idx, ok := inScope[id]
		if !ok {
			return nil
		}
		o := &s.Objects[idx]
		if o.Kind != "view" || digest != o.DefinitionDigest {
			s.gap(o.Qualified(), "view_definition_changed")
			return nil
		}
		var v sqlsyntax.ViewDefinition
		switch {
		case !ansi || !quoted:
			v = sqlsyntax.RejectedView("SET", "view_session_options")
		case !definition.Valid:
			v = sqlsyntax.RejectedView("VIEW", "byte_limit")
		default:
			v = sqlsyntax.FreezeView(sqlsyntax.Source{ID: o.Key().ID(s.Source), Dialect: sqlsyntax.SQLServer, SQL: definition.String})
		}
		o.View = &v
		return nil
	})
	if err != nil {
		return err
	}
	for _, o := range s.Objects {
		if o.Kind == "view" && o.View == nil {
			s.gap(o.Qualified(), "view_definition_missing")
		}
	}
	return nil
}
