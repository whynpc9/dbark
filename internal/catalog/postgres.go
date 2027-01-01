package catalog

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/source"
)

// Inspect reads the current inventory format for a configured source.
func Inspect(ctx context.Context, db *sql.DB, kind string, schemas []string, expected []Key) (Inventory, error) {
	switch kind {
	case source.SQLServer:
		return InspectSQLServer(ctx, db, schemas, expected)
	case source.Postgres:
		return InspectPostgres(ctx, db, schemas, expected)
	default:
		return Inventory{}, artifact.ErrInvalid
	}
}

// Pin both the cluster and database, even when a database is recreated under
// its old name. Only the fingerprint leaves the reader. The read-only session
// setting protects the operator, it cannot establish a freeze on other sessions.
func PostgresIdentity(ctx context.Context, c interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (Source, Environment, bool, error) {
	s := Source{Kind: source.Postgres}
	e := Environment{Edition: "PostgreSQL", ClientPlatform: runtime.GOOS + "/" + runtime.GOARCH}
	var cluster, oid string
	var ok, visible bool
	err := c.QueryRowContext(ctx, `SELECT current_database(),d.oid::text,
		has_function_privilege('pg_catalog.pg_control_system()', 'EXECUTE'),
		current_setting('server_version'), current_setting('server_version_num')::integer,
		d.datcollate,current_setting('TimeZone'),
		current_setting('server_encoding')='UTF8' AND current_setting('client_encoding')='UTF8'
		AND current_setting('DateStyle')='ISO, YMD' AND current_setting('search_path')='pg_catalog' AND current_setting('TimeZone')='UTC'
		AND current_setting('transaction_read_only')='on' AND current_setting('row_security')='off'
		AND NOT pg_is_in_recovery()
		FROM pg_catalog.pg_database d WHERE datname=current_database()`).
		Scan(&s.Database, &oid, &visible, &s.ProductVersion, &e.Compatibility, &e.Collation, &e.TimeZone, &ok)
	if err != nil {
		return s, e, false, err
	}
	if !ok || e.Compatibility/10000 != 17 {
		return s, e, false, errors.New("requires PostgreSQL 17 with the read-only UTF8 source session")
	}
	// Referencing a function inside CASE can itself require EXECUTE at
	// query startup. Keep the identity lookup separate so inspect can
	// publish an incomplete inventory for a restricted role.
	if visible {
		if err := c.QueryRowContext(ctx, "SELECT system_identifier::text FROM pg_catalog.pg_control_system()").Scan(&cluster); err != nil {
			return s, e, false, err
		}
	}
	e.CodePage = 65001
	driver, _ := source.Driver(source.Postgres)
	if info, ok := debug.ReadBuildInfo(); ok && driver.Linked(info) {
		e.Driver = &driver
	}
	s.ServerFingerprint, err = artifact.Hash([]string{s.Kind, cluster, oid})
	return s, e, cluster != "", err
}

// One metadata snapshot covers the complete visible catalog and the selected
// schemas. No table data is read by inspect. Capture has its own freeze check.
func InspectPostgres(ctx context.Context, db *sql.DB, schemas []string, expected []Key) (Inventory, error) {
	return inspectPostgres(ctx, db, schemas, expected, PostgresStructureVersion)
}

// InspectBasicPostgres reproduces the v5 catalog for an existing v1 plan.
func InspectBasicPostgres(ctx context.Context, db *sql.DB, schemas []string, expected []Key) (Inventory, error) {
	return inspectPostgres(ctx, db, schemas, expected, ViewVersion)
}

// InspectTypedPostgres retains v6 catalog semantics for existing type approvals.
func InspectTypedPostgres(ctx context.Context, db *sql.DB, schemas []string, expected []Key) (Inventory, error) {
	return inspectPostgres(ctx, db, schemas, expected, PostgresVersion)
}

func inspectPostgres(ctx context.Context, db *sql.DB, schemas []string, expected []Key, version int) (Inventory, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return Inventory{}, err
	}
	defer tx.Rollback()
	src, env, identified, err := PostgresIdentity(ctx, tx)
	if err != nil {
		return Inventory{}, err
	}
	src.Schemas = slices.Clone(schemas)
	s := Snapshot{Source: src, Discovery: &Discovery{Environment: env, Expected: slices.Clone(expected)}}
	if !identified {
		s.gap(src.Database, "cluster_identity_not_visible")
	}
	found := map[string]bool{}
	err = each(ctx, tx, `SELECT n.nspname, has_schema_privilege(n.oid,'USAGE') FROM pg_namespace n WHERE `+pgUserSchema, func(r *sql.Rows) error {
		var name string
		var usage bool
		if err := r.Scan(&name, &usage); err != nil {
			return err
		}
		found[name] = true
		if selected(schemas, name) && !usage {
			s.gap(name, "schema_usage")
		}
		return nil
	})
	if err != nil {
		return Inventory{}, err
	}
	for _, name := range schemas {
		if !found[name] {
			s.gap(name, "schema_not_visible")
		}
	}
	if err := s.postgresObjects(ctx, tx, version); err != nil {
		return Inventory{}, err
	}
	if err := tx.Commit(); err != nil {
		return Inventory{}, err
	}
	return sealScope(s, version)
}

// SealPostgres binds the extended type descriptors and physical hierarchy.
// The generic v5 sealer is retained for existing basic migration approvals.
func SealPostgres(s Snapshot) (Inventory, error) {
	return sealScope(s, PostgresVersion)
}

const pgUserSchema = `n.nspname <> 'information_schema' AND left(n.nspname,3) <> 'pg_'`

func (s *Snapshot) postgresObjects(ctx context.Context, tx *sql.Tx, version int) error {
	typed, structured := version >= PostgresVersion, version >= PostgresStructureVersion
	relations := map[int64]int{}
	err := each(ctx, tx, pgRelations, func(r *sql.Rows) error {
		var o Object
		var oid, file int64
		var read, rls bool
		var features, partitionKey string
		if err := r.Scan(&oid, &file, &o.Schema, &o.Name, &o.Kind, &read, &rls, &features, &partitionKey); err != nil {
			return err
		}
		if typed && o.Kind == "partitioned_table" {
			o.Kind = "table"
			features += "partition_root,"
		}
		s.Discovery.Database = append(s.Discovery.Database, o.Key())
		if !selected(s.Source.Schemas, o.Schema) {
			return nil
		}
		if !read {
			s.gap(o.PostgresName(), "select")
		}
		if rls {
			s.gap(o.PostgresName(), "row_level_security")
		}
		o.Features = flags(features)
		// Detect physical replacement even when the logical shape is identical.
		physical := strconv.FormatInt(oid, 10) + ":" + strconv.FormatInt(file, 10)
		if typed && partitionKey != "" {
			physical += ":" + partitionKey
		}
		o.DefinitionDigest = artifact.SHA256([]byte(physical))
		if o.Kind == "table" || structured && (o.Kind == "view" || o.Kind == "sequence") {
			relations[oid] = len(s.Objects)
		}
		s.Objects = append(s.Objects, o)
		return nil
	})
	if err != nil {
		return err
	}
	err = each(ctx, tx, pgColumns, func(r *sql.Rows) error {
		var col Column
		var oid int64
		var typ, features string
		var mod, key int
		var detail PostgresType
		if err := r.Scan(&oid, &col.Ordinal, &col.Name, &typ, &mod, &col.Nullable, &col.Collation, &features, &key, &detail.Family, &detail.Extension, &detail.OIDCandidate, &detail.Element, &detail.Dimensions); err != nil {
			return err
		}
		i, ok := relations[oid]
		if !ok {
			return nil
		}
		o := &s.Objects[i]
		col.Features = flags(features)
		col.Type = typ
		if typed {
			col.Postgres = &detail
			detail.Modifier = mod
			detail.Semantics = pgSemantics[detail.Family]
			switch typ {
			case "time", "timestamp", "timestamptz":
				col.Scale = mod
				if mod == -1 {
					col.Scale = 6
				}
			case "text", "bytea", "json", "jsonb":
				col.MaxBytes = -1
			case "uuid":
				col.MaxBytes = 16
			}
		}
		switch typ {
		case "int2":
			col.Type, col.MaxBytes = "smallint", 2
		case "int4":
			col.Type, col.MaxBytes = "int", 4
		case "int8":
			col.Type, col.MaxBytes = "bigint", 8
		case "bool":
			col.Type, col.MaxBytes = "boolean", 1
		case "varchar":
			col.Type, col.MaxBytes = "character varying", -1
			if mod > 4 {
				col.MaxBytes = 4 * (mod - 4)
			}
		case "numeric":
			if mod >= 4 {
				col.Precision = ((mod - 4) >> 16) & 65535
				col.Scale = (((mod - 4) & 2047) ^ 1024) - 1024
			}
		}
		o.Columns = append(o.Columns, col)
		if key > 0 {
			for len(o.PrimaryKey) < key {
				o.PrimaryKey = append(o.PrimaryKey, "")
			}
			o.PrimaryKey[key-1] = col.Name
		}
		return nil
	})
	if err != nil {
		return err
	}
	if typed {
		if err := s.postgresHierarchy(ctx, tx, relations); err != nil {
			return err
		}
		if err := s.postgresLargeObjects(ctx, tx); err != nil {
			return err
		}
	}
	if structured {
		if err := s.postgresStructures(ctx, tx, relations); err != nil {
			return err
		}
	}
	// Inventory unsupported objects too. A dependent constraint, index or
	// trigger also marks its parent, so excluding the child cannot silently
	// remove a behavior from an otherwise executable table.
	return each(ctx, tx, pgOtherObjects, func(r *sql.Rows) error {
		var o Object
		var parent int64
		if err := r.Scan(&o.Schema, &o.Kind, &o.Parent, &o.Name, &parent); err != nil {
			return err
		}
		if structured && (o.Kind == "index" || o.Kind == "constraint") {
			return nil
		}
		s.Discovery.Database = append(s.Discovery.Database, o.Key())
		if selected(s.Source.Schemas, o.Schema) {
			if index, ok := relations[parent]; ok {
				t := &s.Objects[index]
				t.Features = append(t.Features, "dependent_"+o.Kind)
				o.Dependencies = []Dependency{{Kind: "parent", ObjectID: t.Key().ID(s.Source)}}
			}
			s.Objects = append(s.Objects, o)
		}
		return nil
	})
}

const pgRelations = `SELECT c.oid::bigint,c.relfilenode::bigint,n.nspname,c.relname,
 CASE c.relkind WHEN 'r' THEN 'table' WHEN 'p' THEN 'partitioned_table' WHEN 'v' THEN 'view'
 WHEN 'm' THEN 'materialized_view' WHEN 'f' THEN 'foreign_table' WHEN 'S' THEN 'sequence' END,
 CASE WHEN c.relkind='S' THEN true ELSE has_table_privilege(c.oid,'SELECT') END,
 c.relrowsecurity OR c.relforcerowsecurity,
 concat(
 CASE WHEN c.relpersistence<>'p' THEN 'not_permanent,' END,
 CASE WHEN c.relispartition OR c.relkind='p' THEN 'partition,' END,
 CASE WHEN EXISTS(SELECT 1 FROM pg_inherits i WHERE i.inhrelid=c.oid OR i.inhparent=c.oid) THEN 'inheritance,' END,
 CASE WHEN c.relhasrules THEN 'rules,' END,
 CASE WHEN c.reloftype<>0 THEN 'typed_table,' END,
 CASE WHEN EXISTS(SELECT 1 FROM pg_index i WHERE i.indrelid=c.oid AND i.indisprimary
      AND (NOT i.indisvalid OR NOT i.indisready OR NOT i.indimmediate OR i.indnkeyatts<>i.indnatts
      OR i.indoption[0]<>0 OR i.indpred IS NOT NULL OR i.indexprs IS NOT NULL)) THEN 'special_primary_key,' END), COALESCE(pg_get_partkeydef(c.oid),'')
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE c.relkind IN ('r','p','v','m','f','S') AND ` + pgUserSchema

const pgColumns = `SELECT c.oid::bigint,a.attnum,a.attname,
 CASE WHEN t.typnamespace='pg_catalog'::regnamespace THEN t.typname::text ELSE format('%I.%I',ns.nspname,t.typname) END,
 a.atttypmod,NOT a.attnotnull,COALESCE(coll.collname,''),
 concat(CASE WHEN a.attidentity<>'' THEN 'identity,' END,
 CASE WHEN a.attgenerated<>'' THEN 'generated,' END,
 CASE WHEN a.atthasdef THEN 'default,' END,
 CASE WHEN a.attcollation<>t.typcollation THEN 'explicit_collation,' END),
 COALESCE(k.ord,0),
 CASE WHEN t.typtype='d' THEN 'domain' WHEN t.typtype='c' THEN 'composite'
 WHEN t.typtype='e' THEN 'enum' WHEN t.typtype='r' THEN 'range' WHEN t.typtype='m' THEN 'multirange'
 WHEN t.typcategory='A' AND t.typelem<>0 THEN 'array' WHEN ext.oid IS NOT NULL THEN 'extension'
 WHEN t.oid='oid'::regtype THEN 'oid' WHEN ns.nspname='pg_catalog' THEN 'builtin' ELSE 'user_defined' END,
 COALESCE(ext.extname::text||'@'||ext.extversion,''),
 t.oid='oid'::regtype OR t.typbasetype='oid'::regtype OR t.typelem='oid'::regtype,
 CASE WHEN t.typtype='d' THEN format_type(t.typbasetype,t.typtypmod)
 WHEN t.typelem<>0 THEN format_type(t.typelem,NULL)
 WHEN t.typtype IN ('r','m') THEN (SELECT format_type(r.rngsubtype,NULL) FROM pg_range r WHERE r.rngtypid=t.oid OR r.rngmultitypid=t.oid)
 ELSE '' END, a.attndims
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
 JOIN pg_type t ON t.oid=a.atttypid JOIN pg_namespace ns ON ns.oid=t.typnamespace
 LEFT JOIN pg_depend dep ON dep.classid='pg_type'::regclass AND dep.objid=t.oid AND dep.deptype='e' AND dep.refclassid='pg_extension'::regclass
 LEFT JOIN pg_extension ext ON ext.oid=dep.refobjid
 LEFT JOIN pg_collation coll ON coll.oid=a.attcollation
 LEFT JOIN pg_constraint pk ON pk.conrelid=c.oid AND pk.contype='p'
 LEFT JOIN LATERAL unnest(pk.conkey) WITH ORDINALITY k(num,ord) ON k.num=a.attnum
 WHERE c.relkind IN ('r','p','v') AND ` + pgUserSchema + ` ORDER BY c.oid,a.attnum`

const pgOtherObjects = `SELECT n.nspname,x.kind,x.parent,x.name,x.parent_id::bigint FROM (
 SELECT c.relnamespace AS ns, 'index' AS kind, c.relname::text AS parent, i.relname::text AS name,c.oid AS parent_id
 FROM pg_index k JOIN pg_class c ON c.oid=k.indrelid JOIN pg_class i ON i.oid=k.indexrelid
 WHERE NOT EXISTS (SELECT 1 FROM pg_constraint a WHERE a.conindid=i.oid AND a.conrelid=c.oid AND a.contype IN ('p','u','x'))
 UNION ALL SELECT c.relnamespace,'constraint',c.relname,a.conname,c.oid
 FROM pg_constraint a JOIN pg_class c ON c.oid=a.conrelid WHERE a.contype<>'p'
 UNION ALL SELECT c.relnamespace,'trigger',c.relname,t.tgname,c.oid
 FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid WHERE NOT t.tgisinternal
 UNION ALL SELECT p.pronamespace,'routine','',format('%I(%s)',p.proname,pg_get_function_identity_arguments(p.oid)),0
 FROM pg_proc p
 UNION ALL SELECT t.typnamespace,'type','',t.typname,0 FROM pg_type t LEFT JOIN pg_class r ON r.oid=t.typrelid
 WHERE (t.typrelid=0 OR r.relkind='c') AND NOT EXISTS (SELECT 1 FROM pg_type base WHERE base.typarray=t.oid)
) x JOIN pg_namespace n ON n.oid=x.ns WHERE ` + pgUserSchema
