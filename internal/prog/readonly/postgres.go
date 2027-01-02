package readonly

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// PostgreSQL supplies the source contract for a single, unambiguous routine.
// This narrow projection must never be used as a full migration inventory.
func PostgreSQL(ctx context.Context, cfg config.Source, schema, name string) (inventory.Inventory, *difftest.Contract, error) {
	if cfg.Kind != source.Postgres {
		return inventory.Inventory{}, nil, ErrImpure
	}
	db, err := connect(cfg)
	if err != nil {
		return inventory.Inventory{}, nil, err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(ctx, difftest.CallTimeout)
	defer cancel()
	tx, err := begin(ctx, db, source.Postgres)
	if err != nil {
		return inventory.Inventory{}, nil, err
	}
	inv, k, _, err := loadPostgres(ctx, tx, cfg.Schemas, schema, name)
	if tx.Rollback() != nil {
		return inventory.Inventory{}, nil, ErrProtection
	}
	return inv, k, err
}

type pgReader struct {
	tx       *sql.Tx
	snapshot inventory.Snapshot
	identity []string
	objects  map[pgName]*inventory.Object
}

type pgName struct{ schema, name string }

func loadPostgres(ctx context.Context, tx *sql.Tx, schemas []string, schema, name string) (inventory.Inventory, *difftest.Contract, string, error) {
	var empty inventory.Inventory
	timeout := strconv.FormatInt(difftest.CallTimeout.Milliseconds(), 10)
	if _, err := tx.ExecContext(ctx, "SELECT pg_catalog.set_config('statement_timeout',$1,true)", timeout); err != nil {
		return empty, nil, "", ErrProtection
	}
	src, _, visible, err := catalog.PostgresIdentity(ctx, tx)
	if err != nil || !visible {
		return empty, nil, "", ErrProtection
	}
	var role, oid string
	if err := tx.QueryRowContext(ctx, `SELECT current_user,r.oid::text FROM pg_catalog.pg_roles r
		WHERE r.rolname=current_user AND current_user=session_user AND NOT r.rolsuper
		AND NOT (r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
		AND current_setting('standard_conforming_strings')='on'
		AND (SELECT setting FROM pg_catalog.pg_settings WHERE name='statement_timeout' AND unit='ms')=$1`, timeout).Scan(&role, &oid); err != nil {
		return empty, nil, "", ErrProtection
	}
	src.Schemas = slices.Clone(schemas)
	r := pgReader{tx: tx, snapshot: inventory.Snapshot{Source: src}, identity: []string{src.ServerFingerprint, role, oid}, objects: map[pgName]*inventory.Object{}}
	o, out, err := r.read(ctx, pgName{schema, name}, 0)
	if err != nil {
		return empty, nil, "", err
	}
	inv, err := inventory.Seal(r.snapshot)
	if err != nil {
		return empty, nil, "", ErrImpure
	}
	if _, err := closure(inv, o.StableID); err != nil {
		return empty, nil, "", err
	}
	k := &difftest.Contract{StableID: o.StableID, Schema: schema, Name: name, Outline: out, Returns: difftest.Field{Column: o.Signature.Returns.Column()}}
	for _, p := range o.Signature.Parameters {
		k.Parameters = append(k.Parameters, difftest.Field{Source: p.Name, Column: p.Column()})
	}
	hash, err := artifact.Hash(r.identity)
	return inv, k, hash, err
}

// Only built-in integer types and invoker rights enter the expression
// grammar. Defaults, support hooks, per-function settings and overloads
// would introduce resolution paths this reader cannot prove.
const pgRoutine = `
SELECT p.oid::text,p.xmin::text,l.lanname,p.provolatile::text,
       format('%I(%s)',p.proname,pg_get_function_identity_arguments(p.oid)),
       p.proargtypes::text,COALESCE(array_to_json(p.proargnames)::text,'[]'),p.prorettype::text,
       pg_get_functiondef(p.oid),p.prosrc,p.prosqlbody IS NOT NULL
FROM pg_catalog.pg_proc p
JOIN pg_catalog.pg_namespace n ON p.pronamespace=n.oid
JOIN pg_catalog.pg_language l ON p.prolang=l.oid
WHERE n.nspname=$1 AND p.proname=$2 AND p.prokind='f' AND p.provolatile IN ('i','s')
 AND l.lanname IN ('sql','plpgsql') AND l.lanpltrusted AND NOT p.prosecdef AND NOT p.proretset
 AND p.proconfig IS NULL AND p.prosupport=0 AND p.provariadic=0 AND p.pronargdefaults=0 AND p.proargmodes IS NULL
 AND p.prorettype IN (20,21,23) AND p.proargtypes::oid[] <@ ARRAY[20,21,23]::oid[]
 AND has_function_privilege(p.oid,'EXECUTE') AND has_schema_privilege(n.oid,'USAGE')
 AND NOT has_schema_privilege(n.oid,'CREATE') AND NOT pg_has_role(p.proowner,'USAGE') AND NOT pg_has_role(p.proowner,'SET')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_proc x WHERE x.pronamespace=p.pronamespace AND x.proname=p.proname AND x.oid<>p.oid)`

const pgDependencies = `
SELECT d.deptype::text,d.refclassid='pg_proc'::regclass,n.nspname,p.proname
FROM pg_catalog.pg_depend d
LEFT JOIN pg_catalog.pg_proc p ON d.refclassid='pg_proc'::regclass AND d.refobjid=p.oid
LEFT JOIN pg_catalog.pg_namespace n ON p.pronamespace=n.oid
WHERE d.classid='pg_proc'::regclass AND d.objid=$1::text::oid
 AND NOT (d.deptype='n' AND d.refclassid IN ('pg_namespace'::regclass,'pg_language'::regclass))
ORDER BY d.refobjid`

func (r *pgReader) read(ctx context.Context, n pgName, depth int) (*inventory.Object, *outline.Outline, error) {
	if depth >= 64 || n.name == "" || n.schema == "" || strings.HasPrefix(n.schema, "pg_") || n.schema == "information_schema" ||
		len(r.snapshot.Source.Schemas) > 0 && !slices.Contains(r.snapshot.Source.Schemas, n.schema) {
		return nil, nil, ErrImpure
	}
	if o, ok := r.objects[n]; ok {
		if o == nil {
			return nil, nil, ErrImpure
		}
		return o, nil, nil
	}
	r.objects[n] = nil
	o := &inventory.Object{Schema: n.schema, Kind: inventory.ScalarFunction, NativeKind: "routine",
		QualifiedName: catalog.QuotePostgres(n.schema) + "." + catalog.QuotePostgres(n.name),
		Security:      &inventory.Security{ExecuteAs: "caller"}, Dependencies: []inventory.Dependency{}}
	var oid, xmin, vol, types, names, ret, sql, body string
	var standard bool
	if err := r.tx.QueryRowContext(ctx, pgRoutine, n.schema, n.name).Scan(&oid, &xmin, &o.Language, &vol, &o.Name, &types, &names, &ret, &sql, &body, &standard); err != nil {
		return nil, nil, ErrImpure
	}
	o.StableID = o.Key().ID(r.snapshot.Source)
	o.Volatility = &inventory.Volatility{Declared: map[string]string{"i": "immutable", "s": "stable"}[vol]}
	o.Definition = inventory.Definition{State: inventory.Readable, SHA256: artifact.SHA256([]byte(sql)), Bytes: len(sql)}
	var params []string
	ordinals := strings.Fields(types)
	if json.Unmarshal([]byte(names), &params) != nil || len(params) > 0 && len(params) != len(ordinals) {
		return nil, nil, ErrImpure
	}
	result := pgInteger(ret)
	o.Signature = &inventory.Signature{Parameters: []inventory.Parameter{}, Returns: &result}
	for i, typ := range ordinals {
		p := pgInteger(typ)
		p.Ordinal, p.Name, p.Mode = i+1, "arg"+strconv.Itoa(i+1), "in"
		if len(params) > 0 && params[i] != "" {
			p.Name = params[i]
		}
		o.Signature.Parameters = append(o.Signature.Parameters, p)
	}
	out := outline.Build(outline.Source{Dialect: sqlsyntax.PostgreSQL, SQL: sql})
	o.Fingerprint = inventory.Fingerprint{Complete: out.Status == outline.Complete, OutlineStatus: out.Status, OutlineVersion: out.FormatVersion, Features: []string{}}
	if !candidate(source.Postgres, *o) {
		return nil, nil, ErrImpure
	}
	callees, err := r.dependencies(ctx, oid)
	if err != nil || !pgBody(*o, out, sql, body, standard, callees) {
		return nil, nil, ErrImpure
	}
	r.identity = append(r.identity, o.StableID, oid, xmin)
	for _, target := range callees {
		dep, _, err := r.read(ctx, target, depth+1)
		if err != nil {
			return nil, nil, err
		}
		o.Dependencies = append(o.Dependencies, inventory.Dependency{Schema: dep.Schema, Name: dep.Name, Kind: dep.NativeKind, StableID: dep.StableID,
			State: inventory.Resolved, Uses: []string{"execute"}, Catalog: true, Parsed: true})
	}
	slices.SortFunc(o.Dependencies, func(a, b inventory.Dependency) int { return strings.Compare(a.StableID, b.StableID) })
	r.objects[n] = o
	r.snapshot.Objects = append(r.snapshot.Objects, *o)
	return o, out, nil
}

func (r *pgReader) dependencies(ctx context.Context, oid string) ([]pgName, error) {
	rows, err := r.tx.QueryContext(ctx, pgDependencies, oid)
	if err != nil {
		return nil, ErrImpure
	}
	defer rows.Close()
	var out []pgName
	for rows.Next() {
		var n pgName
		var normal string
		var routine bool
		if rows.Scan(&normal, &routine, &n.schema, &n.name) != nil || normal != "n" || !routine {
			return nil, ErrImpure
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func pgInteger(oid string) inventory.Parameter {
	return inventory.Parameter{Type: map[string]string{"20": "bigint", "21": "smallint", "23": "int"}[oid], Nullable: true}
}
