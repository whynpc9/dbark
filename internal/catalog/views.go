package catalog

import (
	"context"
	"database/sql"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// Read the module with its creation settings. A digest different from the
// earlier catalog pass means this is not a single trustworthy inventory.
func (s *Snapshot) views(ctx context.Context, conn *sql.Conn, inScope map[int]int, version int, byID map[int]Key) error {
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
			freeze := sqlsyntax.FreezeView
			if version == PrereqVersion {
				freeze = sqlsyntax.FreezeViewCalls
			}
			v = freeze(sqlsyntax.Source{ID: o.Key().ID(s.Source), Dialect: sqlsyntax.SQLServer, SQL: definition.String})
		}
		o.View = &v
		return nil
	})
	if err != nil {
		return err
	}
	for i := range s.Objects {
		o := &s.Objects[i]
		if o.View != nil && o.View.Grammar == sqlsyntax.CallGrammar {
			s.resolveViewCalls(ctx, conn, o, byID)
		}
		if o.Kind == "view" && o.View == nil {
			s.gap(o.Qualified(), "view_definition_missing")
		}
	}
	return ctx.Err()
}

// SQL Server marks a scalar call in a non-schema-bound view ambiguous
// even when it supplies an object_id. Require a second, unambiguous binding
// from the current module. Denied, partial and failed lookups prove nothing.
func (s *Snapshot) resolveViewCalls(ctx context.Context, conn *sql.Conn, o *Object, byID map[int]Key) {
	rows, err := conn.QueryContext(ctx, `SELECT referenced_id, referenced_schema_name, referenced_entity_name
		FROM sys.dm_sql_referenced_entities(@p1, 'OBJECT')
		WHERE referenced_class=1 AND referenced_server_name IS NULL AND referenced_database_name IS NULL
		AND referenced_id IS NOT NULL AND referenced_minor_id=0 AND is_caller_dependent=0
		AND is_ambiguous=0 AND is_incomplete=0 AND referenced_schema_name IS NOT NULL`, o.Qualified())
	if err != nil {
		return
	}
	defer rows.Close()
	proven := map[string]bool{}
	for rows.Next() {
		var id int
		var schema, name string
		if rows.Scan(&id, &schema, &name) != nil {
			return
		}
		if k := byID[id]; k.Kind == "sql_scalar_function" && k.Schema == schema && k.Name == name {
			proven[k.ID(s.Source)] = true
		}
	}
	if rows.Err() != nil || rows.Close() != nil {
		return
	}
	for i, d := range o.Dependencies {
		if d.Kind == AmbiguousFunction && proven[d.ObjectID] {
			o.Dependencies[i].Kind = "expression"
		}
	}
}
