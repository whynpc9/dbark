package catalog

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/source"
)

// InspectSQLServer reads catalog views on one connection. No identifiers
// from the user or the database are interpolated into the queries. A grant
// on one schema alone cannot establish visibility of cross-schema policies.
func InspectSQLServer(ctx context.Context, db *sql.DB, schemas []string, expected []Key) (Inventory, error) {
	return inspectSQLServer(ctx, db, schemas, &Discovery{Expected: slices.Clone(expected)}, FormatVersion)
}

// InspectPrereqSQLServer keeps the historical v5 contract when no call
// was retained. Only the SQL Server to DM8 route opts in to this grammar.
func InspectPrereqSQLServer(ctx context.Context, db *sql.DB, schemas []string, expected []Key) (Inventory, error) {
	return inspectSQLServer(ctx, db, schemas, &Discovery{Expected: slices.Clone(expected)}, PrereqVersion)
}

// InspectGeneratorSQLServer reproduces inventory v4 for approved v6–v9 plans.
func InspectGeneratorSQLServer(ctx context.Context, db *sql.DB, schemas []string, expected []Key) (Inventory, error) {
	return inspectSQLServer(ctx, db, schemas, &Discovery{Expected: slices.Clone(expected)}, GeneratorVersion)
}

// InspectStructureSQLServer reproduces inventory v3 for an approved v5 plan.
func InspectStructureSQLServer(ctx context.Context, db *sql.DB, schemas []string, expected []Key) (Inventory, error) {
	return inspectSQLServer(ctx, db, schemas, &Discovery{Expected: slices.Clone(expected)}, StructureVersion)
}

// InspectScopeSQLServer reproduces the inventory approved by v4 plans.
func InspectScopeSQLServer(ctx context.Context, db *sql.DB, schemas []string, expected []Key) (Inventory, error) {
	return inspectSQLServer(ctx, db, schemas, &Discovery{Expected: slices.Clone(expected)}, ScopeVersion)
}

// Pre-scope plans bind the original v1 snapshot byte for byte. They cannot
// consume a new checklist, schema map or exclusion approval.
func InspectLegacySQLServer(ctx context.Context, db *sql.DB, schemas []string) (Inventory, error) {
	return inspectSQLServer(ctx, db, schemas, nil, 1)
}

func inspectSQLServer(ctx context.Context, db *sql.DB, schemas []string, discovery *Discovery, version int) (Inventory, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return Inventory{}, err
	}
	defer conn.Close()
	s := Snapshot{Source: Source{Kind: "sqlserver", Schemas: slices.Clone(schemas)}, Discovery: discovery}
	var server string
	var visible, major int
	err = conn.QueryRowContext(ctx, `SELECT CONVERT(nvarchar(128),SERVERPROPERTY('ServerName')), DB_NAME(),
        CONVERT(nvarchar(128),SERVERPROPERTY('ProductVersion')), CONVERT(int,SERVERPROPERTY('ProductMajorVersion')),
        COALESCE(HAS_PERMS_BY_NAME(DB_NAME(),'DATABASE','VIEW DEFINITION'),0)`).
		Scan(&server, &s.Source.Database, &s.Source.ProductVersion, &major, &visible)
	if err != nil {
		return Inventory{}, err
	}
	if server == "" || major < 16 {
		return Inventory{}, errors.New("requires SQL Server 2022 catalog")
	}
	s.Source.ServerFingerprint = artifact.SHA256([]byte(server))
	if visible != 1 {
		s.gap(s.Source.Database, "view_definition")
	}
	if discovery != nil {
		discovery.Environment.ClientPlatform = runtime.GOOS + "/" + runtime.GOARCH
		driver, _ := source.Driver(source.SQLServer)
		if info, ok := debug.ReadBuildInfo(); ok && driver.Linked(info) {
			discovery.Environment.Driver = &driver
		}
	}
	if err := s.readSQLServer(ctx, conn, version); err != nil {
		// Preserve the identities we could observe on a catalog SELECT
		// denial. Timeouts, connection loss and other query errors are fatal.
		var serverErr interface{ SQLErrorNumber() int32 }
		if discovery == nil || !errors.As(err, &serverErr) || serverErr.SQLErrorNumber() != 229 {
			return Inventory{}, err
		}
		s.gap(s.Source.Database, "catalog_not_visible")
	}
	if discovery == nil {
		return seal(s)
	}
	if version == PrereqVersion {
		return Seal(s)
	}
	return sealScope(s, version)
}

func (s *Snapshot) readSQLServer(ctx context.Context, conn *sql.Conn, version int) error {
	schemas, discovery := s.Source.Schemas, s.Discovery
	// A lower-level DENY can hide the entire row from sys.objects even
	// with VIEW DEFINITION at the database level. Its scope may be unknowable.
	var denied int
	err := conn.QueryRowContext(ctx, `SELECT CASE WHEN EXISTS (
        SELECT 1 FROM sys.database_permissions p JOIN sys.user_token u ON u.principal_id=p.grantee_principal_id
        WHERE p.state='D' AND p.class IN (1,3,6,10) AND p.permission_name='VIEW DEFINITION')
        THEN 1 ELSE 0 END`).Scan(&denied)
	if err != nil {
		return err
	}
	if denied != 0 {
		s.gap(s.Source.Database, "definition_denied")
	}
	found := map[string]bool{}
	if err = each(ctx, conn, `SELECT name,COALESCE(HAS_PERMS_BY_NAME(QUOTENAME(name),'SCHEMA','VIEW DEFINITION'),0)
        FROM sys.schemas WHERE name NOT IN ('sys','INFORMATION_SCHEMA')`, func(r *sql.Rows) error {
		var name string
		var definition int
		if err := r.Scan(&name, &definition); err != nil {
			return err
		}
		found[name] = true
		if definition != 1 && selected(schemas, name) {
			s.gap(QuoteSQLServer(name), "view_definition")
		}
		return nil
	}); err != nil {
		return err
	}
	for _, name := range schemas {
		if !found[name] {
			s.gap(QuoteSQLServer(name), "schema_not_visible")
		}
	}
	objects := make(map[int]int)
	byID := make(map[int]Key)
	inScope := make(map[int]int)
	if err = each(ctx, conn, objectsSQL, func(r *sql.Rows) error {
		var o Object
		var features string
		var id, readable, definition int
		if err := r.Scan(&id, &o.Schema, &o.Name, &o.Parent, &o.Kind, &features, &readable, &definition); err != nil {
			return err
		}
		if discovery != nil {
			discovery.Database = append(discovery.Database, o.Key())
			if id != 0 {
				byID[id] = o.Key()
			}
		}
		if !selected(schemas, o.Schema) {
			return nil
		}
		if id != 0 {
			inScope[id] = len(s.Objects)
		}
		o.Features = flags(features)
		if readable != 1 {
			s.gap(o.Qualified(), "select")
		}
		if definition != 1 {
			s.gap(o.Qualified(), "view_definition")
		}
		if slices.Contains(o.Features, "row_security") {
			s.gap(o.Qualified(), "row_security")
		}
		if slices.Contains(o.Features, "encrypted_definition") {
			s.gap(o.Qualified(), "encrypted_definition")
		}
		if o.Kind == "table" || o.Kind == "view" {
			objects[id] = len(s.Objects)
		}
		s.Objects = append(s.Objects, o)
		return nil
	}); err != nil {
		return err
	}
	if err = each(ctx, conn, columnsSQL, func(r *sql.Rows) error {
		var c Column
		var id, pk, readable int
		var features string
		if err := r.Scan(&id, &c.Ordinal, &c.Name, &c.Type, &c.MaxBytes, &c.Precision, &c.Scale, &c.Nullable, &c.Collation, &features, &pk, &readable); err != nil {
			return err
		}
		index, ok := objects[id]
		if !ok {
			return nil
		}
		o := &s.Objects[index]
		c.Features = flags(features)
		scope := o.Qualified() + "." + QuoteSQLServer(c.Name)
		if readable != 1 {
			s.gap(scope, "select")
		}
		if c.Type == "<unknown>" {
			s.gap(scope, "type_not_visible")
		}
		o.Columns = append(o.Columns, c)
		// columnsSQL orders keys by key_ordinal, not by column_id.
		if pk > 0 {
			o.PrimaryKey = append(o.PrimaryKey, c.Name)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, index := range objects {
		if len(s.Objects[index].Columns) == 0 {
			s.gap(s.Objects[index].Qualified(), "columns_not_visible")
		}
	}
	if discovery == nil {
		return nil
	}
	if err := s.details(ctx, conn, byID, inScope, version); err != nil || version < StructureVersion {
		return err
	}
	if err := s.structures(ctx, conn, inScope, version); err != nil || version < GeneratorVersion {
		return err
	}
	if err := s.generators(ctx, conn, byID, inScope); err != nil || version < ViewVersion {
		return err
	}
	return s.views(ctx, conn, inScope, version, byID)
}

func (s *Snapshot) gap(scope, reason string) {
	s.Gaps = append(s.Gaps, Gap{Scope: scope, Reason: reason})
}

func selected(schemas []string, name string) bool {
	return len(schemas) == 0 || slices.Contains(schemas, name)
}

func each(ctx context.Context, c interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query string, read func(*sql.Rows) error, args ...any) error {
	rows, err := c.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := read(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func flags(list string) []string {
	if list == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(list, ","), ",")
}

// Represent the primary key within its table, without the server-generated
// constraint name. Use sys.types for declared table type names and skip
// generated TT backing objects. XML collection 1 is built into SQL Server.
const objectsSQL = `
SELECT o.object_id,s.name,o.name,COALESCE(parent.name,N''),
    CASE o.type WHEN 'U' THEN 'table' WHEN 'V' THEN 'view' WHEN 'SO' THEN 'sequence'
        ELSE LOWER(RTRIM(o.type_desc)) END,
    CONCAT(
        CASE WHEN t.temporal_type<>0 THEN 'temporal,' END,
        CASE WHEN t.is_memory_optimized=1 THEN 'memory_optimized,' END,
        CASE WHEN t.is_filetable=1 THEN 'filetable,' END,
        CASE WHEN t.is_external=1 THEN 'external,' END,
        CASE WHEN t.is_node=1 OR t.is_edge=1 THEN 'graph,' END,
        CASE WHEN t.ledger_type<>0 THEN 'ledger,' END,
        CASE WHEN EXISTS(SELECT 1 FROM sys.fulltext_indexes f WHERE f.object_id=o.object_id) THEN 'fulltext,' END,
        CASE WHEN t.is_tracked_by_cdc=1 OR t.is_replicated=1 THEN 'replication,' END,
        CASE WHEN OBJECTPROPERTYEX(o.object_id,'IsEncrypted')=1 THEN 'encrypted_definition,' END,
        CASE WHEN EXISTS(SELECT 1 FROM sys.security_predicates p WHERE p.target_object_id=o.object_id) THEN 'row_security,' END,
        CASE WHEN EXISTS(SELECT 1 FROM sys.indexes i JOIN sys.partition_schemes ps
            ON ps.data_space_id=i.data_space_id WHERE i.object_id=o.object_id) THEN 'partitioned,' END,
        CASE WHEN EXISTS(SELECT 1 FROM sys.indexes i WHERE i.object_id=o.object_id AND i.is_primary_key=1
            AND (i.is_disabled=1 OR i.ignore_dup_key=1)) THEN 'nonstandard_primary_key,' END,
        CASE WHEN EXISTS(SELECT 1 FROM sys.objects child WHERE child.parent_object_id=o.object_id
            AND child.is_ms_shipped=0 AND child.type<>'PK') THEN 'dependent_object,' END,
        CASE WHEN EXISTS(SELECT 1 FROM sys.indexes i WHERE i.object_id=o.object_id
            AND i.index_id>0 AND i.is_primary_key=0) THEN 'secondary_index,' END),
    CASE WHEN o.type IN ('U','V') THEN COALESCE(HAS_PERMS_BY_NAME(q.n,'OBJECT','SELECT'),0) ELSE 1 END,
    CASE WHEN o.type IN ('U','V') THEN COALESCE(HAS_PERMS_BY_NAME(q.n,'OBJECT','VIEW DEFINITION'),0) ELSE 1 END
FROM sys.objects o JOIN sys.schemas s ON s.schema_id=o.schema_id
LEFT JOIN sys.tables t ON t.object_id=o.object_id
LEFT JOIN sys.objects parent ON parent.object_id=o.parent_object_id
CROSS APPLY (VALUES(QUOTENAME(s.name)+N'.'+QUOTENAME(o.name))) q(n)
WHERE o.is_ms_shipped=0 AND o.type NOT IN ('PK','TT')
UNION ALL
SELECT 0,s.name,i.name,o.name,'index','',1,1
FROM sys.indexes i JOIN sys.objects o ON o.object_id=i.object_id JOIN sys.schemas s ON s.schema_id=o.schema_id
WHERE o.is_ms_shipped=0 AND o.type<>'TT' AND i.index_id>0 AND i.is_primary_key=0 AND i.is_unique_constraint=0
UNION ALL
SELECT 0,s.name,t.name,N'',CASE WHEN t.is_table_type=1 THEN 'table_type' ELSE 'user_type' END,'',1,1
FROM sys.types t JOIN sys.schemas s ON s.schema_id=t.schema_id
WHERE t.is_user_defined=1
UNION ALL
SELECT 0,s.name,x.name,N'','xml_schema_collection','',1,1
FROM sys.xml_schema_collections x JOIN sys.schemas s ON s.schema_id=x.schema_id
WHERE x.xml_collection_id<>1`

const columnsSQL = `
SELECT o.object_id,c.column_id,c.name,COALESCE(t.name,N'<unknown>'),
    c.max_length,c.precision,c.scale,c.is_nullable,COALESCE(c.collation_name,N''),
    CONCAT(
        CASE WHEN c.user_type_id<>c.system_type_id THEN 'alias_type,' END,
        CASE WHEN c.is_identity=1 THEN 'identity,' END,
        CASE WHEN c.is_computed=1 THEN 'computed,' END,
        CASE WHEN c.default_object_id<>0 OR c.rule_object_id<>0 THEN 'default_or_rule,' END,
        CASE WHEN c.is_sparse=1 OR c.is_column_set=1 THEN 'sparse,' END,
        CASE WHEN c.is_filestream=1 THEN 'filestream,' END,
        CASE WHEN c.is_rowguidcol=1 THEN 'rowguid,' END,
        CASE WHEN c.is_hidden=1 OR c.generated_always_type<>0 THEN 'generated_or_hidden,' END,
        CASE WHEN c.is_masked=1 OR c.encryption_type IS NOT NULL THEN 'masked_or_encrypted,' END,
        CASE WHEN ic.is_descending_key=1 THEN 'descending_key,' END),
    COALESCE(ic.key_ordinal,0),
    COALESCE(HAS_PERMS_BY_NAME(QUOTENAME(s.name)+N'.'+QUOTENAME(o.name),'OBJECT','SELECT',QUOTENAME(c.name),'COLUMN'),0)
FROM sys.columns c JOIN sys.objects o ON o.object_id=c.object_id JOIN sys.schemas s ON s.schema_id=o.schema_id
LEFT JOIN sys.types t ON t.user_type_id=c.user_type_id
LEFT JOIN sys.indexes i ON i.object_id=o.object_id AND i.is_primary_key=1
LEFT JOIN sys.index_columns ic ON ic.object_id=c.object_id AND ic.index_id=i.index_id AND ic.column_id=c.column_id
WHERE o.is_ms_shipped=0 AND o.type IN ('U','V')
ORDER BY o.object_id,ic.key_ordinal,c.column_id`
