package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/structure"
)

// PostgresMember is shared by PG 17 discovery and KingbaseES readback. IDs
// are backend-local and are only used for dependency and ownership checks.
type PostgresMember struct {
	Schema, Table, Name       string
	Class                     string
	ID, Parent, Backing, File int64
	Ordinal                   int
	Rule                      structure.Rule
}

type pgQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const pgNamespace = ` WHERE (($1::text='' AND ` + pgUserSchema + `) OR n.nspname=$1) `

const pgIndexes = `SELECT n.nspname,c.relname,z.relname,c.oid::bigint,z.oid::bigint,z.relfilenode::bigint,
 COALESCE(k.oid,0)::bigint,COALESCE(k.contype::text,''),COALESCE(k.condeferrable,false),COALESCE(k.condeferred,false),
 i.indisunique,COALESCE((to_jsonb(i)->>'indnullsnotdistinct')::boolean,false),
 i.indpred IS NOT NULL, i.indexprs IS NOT NULL, am.amname,
 NOT (i.indisvalid AND i.indisready AND i.indislive),
 i.indimmediate AND i.indnkeyatts=i.indnatts AND NOT i.indisexclusion
 AND NOT EXISTS(SELECT 1 FROM unnest(i.indclass) oc LEFT JOIN pg_opclass op ON op.oid=oc
  WHERE op.oid IS NULL OR NOT op.opcdefault OR op.opcnamespace<>'pg_catalog'::regnamespace)
 AND NOT EXISTS(SELECT 1 FROM unnest(i.indcollation) WITH ORDINALITY x(col,pos)
  JOIN pg_attribute att ON att.attrelid=c.oid AND att.attnum=i.indkey[x.pos::int-1]
  WHERE x.col<>att.attcollation),
 array_to_json(ARRAY(SELECT a.attname::text FROM unnest(i.indkey) WITH ORDINALITY x(num,pos)
 LEFT JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=x.num ORDER BY x.pos))::text,
 i.indoption::text,pg_get_indexdef(z.oid)
 FROM pg_index i JOIN pg_class z ON z.oid=i.indexrelid JOIN pg_am am ON am.oid=z.relam
 JOIN pg_class c ON c.oid=i.indrelid JOIN pg_namespace n ON n.oid=c.relnamespace
 LEFT JOIN pg_constraint k ON k.conindid=z.oid AND k.conrelid=c.oid AND k.contype IN ('p','u','x')` + pgNamespace

const pgConstraints = `SELECT n.nspname,c.relname,k.conname,c.oid::bigint,k.oid::bigint,k.contype::text,
 NOT k.convalidated,k.condeferrable,k.condeferred,COALESCE(pg_get_expr(k.conbin,c.oid),''),
 array_to_json(ARRAY(SELECT a.attname::text FROM unnest(k.conkey) WITH ORDINALITY x(num,pos)
 JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=x.num ORDER BY x.pos))::text,
 COALESCE(rn.nspname,''),COALESCE(r.relname,''),
 array_to_json(ARRAY(SELECT a.attname::text FROM unnest(k.confkey) WITH ORDINALITY x(num,pos)
 JOIN pg_attribute a ON a.attrelid=r.oid AND a.attnum=x.num ORDER BY x.pos))::text,
 k.confmatchtype::text,k.confdeltype::text,k.confupdtype::text,
 (to_jsonb(k)->>'confdelsetcols') IS NOT NULL,
 (SELECT count(*)<>4 OR bool_or(NOT t.tgisinternal OR t.tgenabled<>'O') FROM pg_trigger t WHERE t.tgconstraint=k.oid),
 pg_get_constraintdef(k.oid)
 FROM pg_constraint k JOIN pg_class c ON c.oid=k.conrelid JOIN pg_namespace n ON n.oid=c.relnamespace
 LEFT JOIN pg_class r ON r.oid=k.confrelid LEFT JOIN pg_namespace rn ON rn.oid=r.relnamespace` + pgNamespace + ` AND k.contype NOT IN ('p','u','x')`

const pgDefaults = `SELECT n.nspname,c.relname,a.attname,c.oid::bigint,d.oid::bigint,
 a.attnum,a.attgenerated::text,pg_get_expr(d.adbin,c.oid),COALESCE(sn.nspname,''),COALESCE(seq.relname,'')
 FROM pg_attrdef d JOIN pg_class c ON c.oid=d.adrelid JOIN pg_namespace n ON n.oid=c.relnamespace
 JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=d.adnum
 LEFT JOIN LATERAL (SELECT s.relnamespace,s.relname FROM pg_depend dep JOIN pg_class s ON s.oid=dep.refobjid
 WHERE dep.classid='pg_attrdef'::regclass AND dep.objid=d.oid AND dep.refclassid='pg_class'::regclass
 AND s.relkind='S' AND pg_get_expr(d.adbin,c.oid)=format('nextval(%L::regclass)',s.oid::regclass::text)) seq ON true
 LEFT JOIN pg_namespace sn ON sn.oid=seq.relnamespace` + pgNamespace

func (m *PostgresMember) reject(reason, text string) {
	m.Rule.Rejected = reason
	m.Rule.RejectedHash = artifact.SHA256([]byte(text))
}

func (m *PostgresMember) index(r *sql.Rows) error {
	var kind, names, options, text string
	var nnd, expression, plain bool
	d := &m.Rule
	m.Class = "index"
	if err := r.Scan(&m.Schema, &m.Table, &m.Name, &m.Parent, &m.ID, &m.File, &m.Backing, &kind, &d.Deferrable, &d.Deferred, &d.Unique, &nnd, &d.Filter, &expression, &d.Method, &d.Disabled, &plain, &names, &options, &text); err != nil {
		return err
	}
	d.Kind = structure.Index
	switch kind {
	case "p":
		d.Kind = structure.Primary
	case "u":
		d.Kind = structure.Unique
	case "x":
		m.reject("exclusion_constraint", text)
	}
	if d.Unique {
		d.Nulls = structure.Distinct
		if nnd {
			d.Nulls = structure.NotDistinct
		}
	}
	var keys []string
	if err := json.Unmarshal([]byte(names), &keys); err != nil {
		return err
	}
	opts := strings.Fields(options)
	for i, name := range keys {
		if name == "" || i >= len(opts) || opts[i] != "0" && opts[i] != "3" {
			plain = false
			continue
		}
		d.Keys = append(d.Keys, structure.Key{Name: name, Descending: opts[i] == "3"})
	}
	switch {
	case expression:
		m.reject("expression_index", text)
	case d.Filter:
		m.reject("filtered_index", text)
	case !plain:
		m.reject("index_opclass_collation_include_or_null_order", text)
	}
	return nil
}

func (m *PostgresMember) constraint(r *sql.Rows) error {
	var kind, names, columns, expr, match, del, upd, text string
	var partial, disabled bool
	var ref structure.Reference
	d := &m.Rule
	m.Class = "constraint"
	if err := r.Scan(&m.Schema, &m.Table, &m.Name, &m.Parent, &m.ID, &kind, &d.Untrusted, &d.Deferrable, &d.Deferred, &expr, &names, &ref.Schema, &ref.Table, &columns, &match, &del, &upd, &partial, &disabled, &text); err != nil {
		return err
	}
	switch kind {
	case "c":
		d.Kind = structure.Check
		d.ParsePostgres(expr)
	case "f":
		d.Kind = structure.Foreign
		var keys []string
		if json.Unmarshal([]byte(names), &keys) != nil || json.Unmarshal([]byte(columns), &ref.Columns) != nil {
			return artifact.ErrInvalid
		}
		for _, name := range keys {
			d.Keys = append(d.Keys, structure.Key{Name: name})
		}
		actions := map[string]string{"a": "NO ACTION", "c": "CASCADE", "n": "SET NULL", "r": "RESTRICT", "d": "SET DEFAULT"}
		ref.Match = map[string]string{"s": "SIMPLE", "f": "FULL", "p": "PARTIAL"}[match]
		ref.Delete, ref.Update = actions[del], actions[upd]
		d.Reference = &ref
		if partial || disabled {
			m.reject("partial_action_or_trigger_mode", text)
		}
	default:
		d.Kind = "constraint"
		m.reject("constraint", text)
	}
	return nil
}

func (m *PostgresMember) defaultRule(r *sql.Rows) error {
	var generated, expr string
	var seq structure.SequenceName
	m.Class = "attrdef"
	if err := r.Scan(&m.Schema, &m.Table, &m.Name, &m.Parent, &m.ID, &m.Ordinal, &generated, &expr, &seq.Schema, &seq.Name); err != nil {
		return err
	}
	d := &m.Rule
	d.Column = m.Name
	switch {
	case generated == "s":
		d.Kind, d.Persisted, d.Deterministic, d.Precise = structure.Generated, true, true, true
		d.ParsePostgres(expr)
	case seq.Schema != "":
		d.Kind, d.Sequence = structure.Default, &seq
	default:
		d.Kind = structure.Default
		d.ParsePostgres(expr)
	}
	return nil
}

func ReadPostgresMembers(ctx context.Context, q pgQuery, schema string) ([]PostgresMember, error) {
	var out []PostgresMember
	for _, step := range []struct {
		sql  string
		read func(*PostgresMember, *sql.Rows) error
	}{{pgIndexes, (*PostgresMember).index}, {pgConstraints, (*PostgresMember).constraint}, {pgDefaults, (*PostgresMember).defaultRule}} {
		if err := each(ctx, q, step.sql, func(r *sql.Rows) error {
			var m PostgresMember
			if err := step.read(&m, r); err != nil {
				return err
			}
			out = append(out, m)
			return nil
		}, schema); err != nil {
			return nil, err
		}
	}
	return out, nil
}
