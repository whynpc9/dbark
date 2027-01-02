package catalog

import (
	"context"
	"database/sql"
	"slices"
)

// SQLServerTransitionCase is used by both catalog readers on the raw
// sys.sql_expression_dependencies columns, before COALESCE or class folding.
// The caller must also check that the owner is a SQL Server DML trigger.
const SQLServerTransitionCase = `CASE WHEN referencing_class=1 AND referenced_class=1 AND referenced_id IS NULL AND referenced_server_name IS NULL
			AND referenced_database_name IS NULL AND referenced_schema_name IS NULL AND is_caller_dependent=0
			AND is_ambiguous=0 AND referencing_minor_id=0 AND referenced_minor_id=0
			AND (referenced_entity_name COLLATE Latin1_General_100_BIN2 LIKE N'[Ii][Nn][Ss][Ee][Rr][Tt][Ee][Dd]'
				OR referenced_entity_name COLLATE Latin1_General_100_BIN2 LIKE N'[Dd][Ee][Ll][Ee][Tt][Ee][Dd]')
			AND DATALENGTH(referenced_entity_name)=DATALENGTH(RTRIM(referenced_entity_name))
			THEN 1 ELSE 0 END`

// Pin the original definition independently of the structural fingerprint.
// Approved view syntax is collected separately. Catalog edges, including
// unresolved references, remain authoritative even for a manual rewrite.
const detailsSQL = `
SELECT o.object_id, o.parent_object_id, COALESCE(d.parent_column_id,0),
    CASE WHEN o.type IN ('V','FN','IF','TF','P','TR','D','C','R') THEN 1 ELSE 0 END,
    COALESCE(LOWER(CONVERT(varchar(64),HASHBYTES('SHA2_256',OBJECT_DEFINITION(o.object_id)),2)),''),
    CONCAT(
        CASE WHEN EXISTS(SELECT 1 FROM sys.security_predicates p WHERE p.target_object_id=o.object_id
              AND p.predicate_type_desc='FILTER') THEN 'row_filter,' END,
        CASE WHEN t.temporal_type=1 THEN 'history_table,' END,
        CASE WHEN t.ledger_type=1 THEN 'ledger_history,' END,
        CASE WHEN t.is_remote_data_archive_enabled=1 THEN 'stretch,' END,
        CASE WHEN t.filestream_data_space_id IS NOT NULL AND t.filestream_data_space_id<>0 THEN 'filestream,' END,
        CASE WHEN EXISTS(SELECT 1 FROM sys.change_tracking_tables ct WHERE ct.object_id=o.object_id)
             THEN 'change_tracking,' END)
FROM sys.objects o
LEFT JOIN sys.tables t ON t.object_id=o.object_id
LEFT JOIN sys.default_constraints d ON d.object_id=o.object_id
WHERE o.is_ms_shipped=0 AND o.type NOT IN ('PK','TT')`

func (s *Snapshot) details(ctx context.Context, conn *sql.Conn, byID map[int]Key, inScope map[int]int, version int) error {
	e := &s.Discovery.Environment
	var expressions int
	err := conn.QueryRowContext(ctx, `SELECT CONVERT(nvarchar(128),SERVERPROPERTY('Edition')),
		compatibility_level, collation_name, COALESCE(CONVERT(int,COLLATIONPROPERTY(collation_name,'CodePage')),0),
		COALESCE(CURRENT_TIMEZONE_ID(),N''),
		COALESCE(HAS_PERMS_BY_NAME('sys.sql_expression_dependencies','OBJECT','SELECT'),0)
		FROM sys.databases WHERE database_id=DB_ID()`).
		Scan(&e.Edition, &e.Compatibility, &e.Collation, &e.CodePage, &e.TimeZone, &expressions)
	if err != nil {
		return err
	}
	add := func(o *Object, kind string, target int, from, to, position int) {
		ref := Dependency{Kind: kind, SourceColumn: from, TargetColumn: to, Position: position}
		if k, ok := byID[target]; ok {
			ref.ObjectID = k.ID(s.Source)
		}
		o.Dependencies = append(o.Dependencies, ref)
	}
	needExpressions := false
	if err := each(ctx, conn, detailsSQL, func(r *sql.Rows) error {
		var id, parent, column, module int
		var digest, features string
		if err := r.Scan(&id, &parent, &column, &module, &digest, &features); err != nil {
			return err
		}
		index, ok := inScope[id]
		if !ok {
			return nil
		}
		o := &s.Objects[index]
		o.Features = append(o.Features, flags(features)...)
		if parent != 0 {
			add(o, "parent", parent, 0, column, 0)
		}
		if module == 1 {
			needExpressions = true
			o.DefinitionDigest = digest
			if digest == "" && !slices.Contains(o.Features, "encrypted_definition") {
				o.Features = append(o.Features, "hidden_definition")
				s.gap(o.Qualified(), "hidden_definition")
			}
		}
		for _, c := range o.Columns {
			if slices.Contains(c.Features, "computed") || slices.Contains(c.Features, "default_or_rule") {
				needExpressions = true
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := each(ctx, conn, `SELECT constraint_object_id,parent_column_id,referenced_object_id,
			referenced_column_id,constraint_column_id FROM sys.foreign_key_columns`, func(r *sql.Rows) error {
		var id, from, target, to, position int
		if err := r.Scan(&id, &from, &target, &to, &position); err != nil {
			return err
		}
		if index, ok := inScope[id]; ok {
			add(&s.Objects[index], "foreign_key", target, from, to, position)
		}
		return nil
	}); err != nil {
		return err
	}
	if !needExpressions {
		return nil
	}
	if expressions != 1 {
		s.gap(s.Source.Database, "expression_dependencies_not_visible")
		return nil
	}
	return each(ctx, conn, `SELECT referencing_id, referencing_minor_id,
		CASE WHEN referenced_class=1 AND referenced_database_name IS NULL AND referenced_server_name IS NULL
			AND is_caller_dependent=0 THEN COALESCE(referenced_id,0) ELSE 0 END,
		referenced_minor_id, is_ambiguous,
		`+SQLServerTransitionCase+`
		FROM sys.sql_expression_dependencies WHERE referencing_class=1`, func(r *sql.Rows) error {
		var id, from, target, to, transition int
		var ambiguous bool
		if err := r.Scan(&id, &from, &target, &to, &ambiguous, &transition); err != nil {
			return err
		}
		if index, ok := inScope[id]; ok {
			kind := "expression"
			// A scalar call in a non-schema-bound view can carry both a
			// referenced_id and is_ambiguous=1. Keep the catalog identity
			// without resolving the call. Older inventories stored no ID.
			switch {
			case transition == 1 && version >= ViewVersion && s.Objects[index].Kind == "sql_trigger":
				kind = TriggerTransition
			case ambiguous && version >= ViewVersion && s.Objects[index].Kind == "view" && byID[target].Kind == "sql_scalar_function":
				kind = AmbiguousFunction
			case ambiguous:
				target = 0
			case byID[target].Kind == "sequence":
				kind = "sequence"
			}
			add(&s.Objects[index], kind, target, from, to, 0)
		}
		return nil
	})
}
