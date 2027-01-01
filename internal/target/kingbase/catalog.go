//go:build kingbasees

package kingbase

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
)

const (
	jobs         = "MIGRATION_JOBS"
	generations  = "TABLE_GENERATIONS"
	steps        = "DDL_STEPS"
	chunks       = "CHUNK_RECEIPTS"
	publications = "TABLE_RECEIPTS"
)

// Each control relation has one non-null primary key, no defaults, and no
// nullable fields. A pending receipt exists only inside the claiming transaction.
var controls = []struct{ name, fields string }{
	{jobs, "run_id text,identity_hash text,catalog_hash text,job_state text"},
	{generations, "table_id text,run_id text,physical_id int8,generation_no int4,table_hash text"},
	{steps, "object_name text,run_id text,physical_id int8,ddl_hash text"},
	{chunks, "chunk_id text,descriptor text,run_id text,table_id text,generation_no int4,physical_id int8,row_qty int8,data_digest text,completed bool,claim_pid int8,claim_xid int8,final_pid int8,final_xid int8"},
	{publications, "table_id text,run_id text,generation_no int4,physical_id int8,table_hash text,chunk_qty int8,row_qty int8"},
}

type column struct {
	Name, Type string
	Mod        int
	Required   bool
}

type definition struct {
	Entry          *plan.Entry
	Name, Key, DDL string
	Ordinal        int
	Columns        []column
}

func (m *migration) definitions(p plan.Plan) ([]definition, error) {
	var all []definition
	for _, o := range p.Generators() {
		all = append(all, definition{Name: o.PhysicalName(), DDL: o.SequenceDDL(), Entry: &o})
	}
	for _, c := range controls {
		d := definition{Name: c.name, Key: "dbk_pk_control_" + strings.ToLower(c.name), Ordinal: 1}
		if c.name == jobs && plan.KingbaseStructure(p.Rules) {
			c.fields += ",final_hash text"
		}
		var fields []string
		for _, f := range strings.Split(c.fields, ",") {
			name, typ, _ := strings.Cut(f, " ")
			d.Columns = append(d.Columns, column{name, typ, -1, true})
			fields = append(fields, f+" NOT NULL")
		}
		d.DDL = "CREATE TABLE " + m.table(d.Name) + " (" + strings.Join(fields, ",") + ",CONSTRAINT " + catalog.QuotePostgres(d.Key) + " PRIMARY KEY (" + d.Columns[0].Name + "))"
		all = append(all, d)
	}
	for _, entry := range append(p.Tables(), p.Views()...) {
		var ddl string
		var err error
		if entry.Kind == "view" {
			ddl, err = p.CreateView(entry)
		} else {
			ddl, err = p.CreateTable(entry)
		}
		if err != nil {
			return nil, err
		}
		obj := entry.Physical()
		d := definition{Name: obj.Name, DDL: ddl, Entry: &entry}
		if len(obj.PrimaryKey) > 0 {
			d.Key = entry.KingbasePK()
		}
		for i, c := range obj.Columns {
			col := column{Name: c.Name, Mod: -1, Required: entry.Kind != "view" && !c.Nullable}
			switch c.Type {
			case "smallint":
				col.Type = "int2"
			case "int":
				col.Type = "int4"
			case "bigint":
				col.Type = "int8"
			case "boolean":
				col.Type = "bool"
			case "character varying":
				col.Type = "varchar"
				if c.MaxBytes > 0 {
					col.Mod = 4 + c.MaxBytes/4
				}
			case "numeric":
				col.Type = "numeric"
				if precision, scale := plan.KingbaseNumeric(c); precision != 0 {
					col.Mod = 4 + (precision << 16) + scale
				}
			case "date", "text", "bytea", "uuid", "json", "jsonb":
				col.Type = c.Type
			case "time", "timestamp", "timestamptz":
				col.Type, col.Mod = c.Type, c.Postgres.Modifier
			default:
				return nil, artifact.ErrInvalid
			}
			if len(obj.PrimaryKey) > 0 && c.Name == obj.PrimaryKey[0] {
				d.Ordinal = i + 1
			}
			d.Columns = append(d.Columns, col)
		}
		all = append(all, d)
	}
	return all, nil
}

type relation struct {
	Primary                                 []string                          `json:",omitempty"`
	Members                                 map[string]catalog.PostgresMember `json:",omitempty"`
	Foreign                                 map[string]catalog.PostgresMember `json:"-"`
	Sequence                                *catalog.PostgresSequence         `json:",omitempty"`
	Position                                *sequencePosition                 `json:"-"`
	View                                    *viewDefinition                   `json:",omitempty"`
	OID, File, Constraint, Index, IndexFile int64
	Key                                     string
	Ordinal                                 int
	Columns                                 []column
}

type schema map[string]relation

func (s schema) match(all []definition) bool {
	if len(s) != len(all) {
		return false
	}
	for _, d := range all {
		v := s[d.Name]
		if v.OID <= 0 || d.Ordinal != v.Ordinal || d.Key != v.Key || !slices.Equal(v.Columns, d.Columns) || !v.matchesStructure(d, all) {
			return false
		}
	}
	return true
}

func (s schema) generations(p plan.Plan) []load.Generation {
	var out []load.Generation
	for _, o := range p.Tables() {
		out = append(out, load.Generation{TableID: o.StableID, Number: 1, PhysicalID: s[o.PhysicalName()].OID})
	}
	return out
}

func each(ctx context.Context, q reader, stmt string, visit func(*sql.Rows) error, args ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (m *migration) empty(ctx context.Context, q reader) (bool, error) {
	var empty bool
	err := q.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM pg_depend WHERE refclassid='pg_namespace'::regclass AND refobjid=$1::oid)
 AND NOT EXISTS (SELECT 1 FROM pg_class WHERE relnamespace=$1::oid)`, m.control.scope).Scan(&empty)
	return empty, err
}

// Read the live physical identities, column order, type modifiers, owner,
// key validity and the complete namespace, including non-table objects.
// RelFileNode changes on truncate and table rewrites even if the OID survives.
func (m *migration) catalog(ctx context.Context, q reader, rules string) (schema, string, error) {
	extended := plan.KingbaseStructure(rules)
	s := schema{}
	err := each(ctx, q, `SELECT c.relname,c.oid::bigint,c.relfilenode::bigint,COALESCE(k.oid::bigint,0),
 COALESCE(idx.oid::bigint,0),COALESCE(idx.relfilenode::bigint,0),COALESCE(k.conname::text,''),COALESCE(k.conkey[1],0),a.attnum,a.attname,t.typname,a.atttypmod,a.attnotnull,
 c.relpersistence='p' AND c.relowner=r.oid AND c.relacl IS NULL AND (c.relfilenode<>0 OR c.relkind='v') AND NOT c.relispartition
 AND NOT c.relhassubclass AND (NOT c.relhasrules OR c.relkind='v')
 AND (NOT c.relhastriggers OR ($2::boolean AND NOT EXISTS(
 SELECT 1 FROM pg_trigger tg LEFT JOIN pg_constraint fk ON fk.oid=tg.tgconstraint
 WHERE tg.tgrelid=c.oid AND (NOT tg.tgisinternal OR tg.tgenabled<>'O' OR fk.contype IS DISTINCT FROM 'f' OR fk.connamespace<>c.relnamespace)))) AND NOT c.relrowsecurity AND NOT c.relforcerowsecurity
 AND NOT EXISTS(SELECT 1 FROM pg_inherits WHERE inhrelid=c.oid OR inhparent=c.oid)
 AND ($2 OR NOT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid=c.oid AND oid IS DISTINCT FROM k.oid))
 AND a.attidentity='' AND NOT a.attisdropped AND ($2 OR (a.attgenerated='' AND NOT a.atthasdef))
 AND a.attcollation=t.typcollation AND a.attacl IS NULL AND t.typnamespace='pg_catalog'::regnamespace
 AND ((k.oid IS NULL AND ($2 OR NOT EXISTS(SELECT 1 FROM pg_index WHERE indrelid=c.oid)))
 OR (k.oid IS NOT NULL AND idx.oid IS NOT NULL AND k.convalidated AND NOT k.condeferrable AND (array_length(k.conkey,1)=1 OR $2)
 AND i.indisprimary AND i.indisunique AND i.indisready AND i.indisvalid AND i.indimmediate
 AND i.indnkeyatts=array_length(k.conkey,1) AND i.indnatts=i.indnkeyatts
 AND NOT EXISTS(SELECT 1 FROM unnest(k.conkey) WITH ORDINALITY x(num,pos)
 WHERE i.indkey[x.pos::int-1]<>x.num OR i.indoption[x.pos::int-1]<>0)
 AND i.indpred IS NULL AND i.indexprs IS NULL AND am.amname='btree' AND idx.relname=k.conname
 AND idx.relnamespace=c.relnamespace AND idx.relowner=r.oid AND idx.relfilenode<>0))
 FROM pg_class c JOIN pg_roles r ON r.rolname=current_user
 JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 JOIN pg_type t ON t.oid=a.atttypid
 LEFT JOIN pg_constraint k ON k.conrelid=c.oid AND k.contype='p'
 LEFT JOIN pg_index i ON i.indrelid=c.oid AND i.indexrelid=k.conindid
 LEFT JOIN pg_class idx ON idx.oid=i.indexrelid LEFT JOIN pg_am am ON am.oid=idx.relam
 WHERE (c.relkind='r' OR ($2 AND c.relkind='v')) AND c.relnamespace=$1::oid ORDER BY c.oid,a.attnum`, func(rows *sql.Rows) error {
		var name string
		var r relation
		var c column
		var attnum int
		var ok bool
		if err := rows.Scan(&name, &r.OID, &r.File, &r.Constraint, &r.Index, &r.IndexFile, &r.Key, &r.Ordinal, &attnum, &c.Name, &c.Type, &c.Mod, &c.Required, &ok); err != nil {
			return err
		}
		prev := s[name]
		if !ok || attnum != len(prev.Columns)+1 || attnum > 1 && prev.OID != r.OID {
			return artifact.ErrInvalid
		}
		r.Columns = append(prev.Columns, c)
		s[name] = r
		return nil
	}, m.control.scope, extended)
	if err != nil {
		return nil, "", err
	}
	indexes := 0
	if extended {
		indexes, err = m.readStructures(ctx, q, s)
		if err != nil {
			return nil, "", err
		}
	}
	relations := len(s) + indexes
	for _, v := range s {
		if v.Index != 0 {
			relations++
		}
	}
	var ok bool
	err = q.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM pg_class WHERE relnamespace=$1::oid)=$3::bigint AND
 (SELECT count(*) FROM pg_depend WHERE refclassid='pg_namespace'::regclass AND refobjid=$1::oid)=$2::bigint
 AND EXISTS(SELECT 1 FROM pg_namespace n JOIN pg_roles r ON r.oid=n.nspowner WHERE n.oid=$1::oid
 AND n.nspname=current_user AND r.rolname=current_user AND n.nspacl IS NULL)`, m.control.scope, len(s), relations).Scan(&ok)
	if err != nil || !ok {
		return nil, "", errors.Join(artifact.ErrInvalid, err)
	}
	hash, err := artifact.Hash(s)
	return s, hash, err
}
