package catalog

import (
	"context"
	"database/sql"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
	"github.com/whynpc9/dbark/internal/structure"
)

type SequenceOwner struct {
	Schema   string `json:"schema"`
	Table    string `json:"table"`
	Column   string `json:"column"`
	Internal bool   `json:"internal,omitempty"`
}

type PostgresSequence struct {
	ID       int64
	Name     string
	Readable bool
	Generator
}

// Never consult a sequence value during discovery. The cache reservation
// and is_called bit are volatile data, sampled together under the freeze.
func ReadPostgresSequences(ctx context.Context, q pgQuery, schema string) ([]PostgresSequence, error) {
	var out []PostgresSequence
	err := each(ctx, q, `SELECT c.oid::bigint,c.relname,has_sequence_privilege(c.oid,'SELECT'),
 t.typname,s.seqstart::text,s.seqincrement::text,s.seqmin::text,s.seqmax::text,s.seqcycle,s.seqcache,
 COALESCE(tn.nspname,''),COALESCE(tb.relname,''),COALESCE(a.attname,''),COALESCE(d.deptype='i',false)
 FROM pg_sequence s JOIN pg_class c ON c.oid=s.seqrelid
 JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_type t ON t.oid=s.seqtypid
 LEFT JOIN pg_depend d ON d.classid='pg_class'::regclass AND d.objid=c.oid AND d.deptype IN ('a','i') AND d.refclassid='pg_class'::regclass
 LEFT JOIN pg_class tb ON tb.oid=d.refobjid LEFT JOIN pg_namespace tn ON tn.oid=tb.relnamespace
 LEFT JOIN pg_attribute a ON a.attrelid=d.refobjid AND a.attnum=d.refobjsubid`+pgNamespace, func(r *sql.Rows) error {
		var s PostgresSequence
		var owner SequenceOwner
		var size int64
		if err := r.Scan(&s.ID, &s.Name, &s.Readable, &s.Type, &s.Start, &s.Increment, &s.Minimum, &s.Maximum, &s.Cycle, &size,
			&owner.Schema, &owner.Table, &owner.Column, &owner.Internal); err != nil {
			return err
		}
		if owner.Schema != "" {
			s.Owner = &owner
		}
		s.CacheSize = &size
		s.Cached = size > 1
		s.Type = map[string]string{"int2": "smallint", "int4": "int", "int8": "bigint"}[s.Type]
		out = append(out, s)
		return nil
	}, schema)
	return out, err
}

type pgID struct {
	class string
	oid   int64
}

func (s *Snapshot) postgresStructures(ctx context.Context, tx *sql.Tx, relations map[int64]int) error {
	members, err := ReadPostgresMembers(ctx, tx, "")
	if err != nil {
		return err
	}
	// OIDs are unique only within each catalog. Track both ends of a default
	// even if its table is outside the user's selected schemas.
	selectedObjects := map[pgID]int{}
	defaults := map[int64]string{}
	for _, m := range members {
		o := Object{Schema: m.Schema, Parent: m.Table, Name: m.Name, Kind: m.Rule.Kind}
		id := pgID{m.Class, m.ID}
		i, selectedParent := relations[m.Parent]
		switch m.Rule.Kind {
		case structure.Primary:
			if selectedParent {
				s.Objects[i].PrimaryIndex = &m.Rule
				selectedObjects[id] = i
			}
			continue
		case structure.Generated:
			if selectedParent {
				t := &s.Objects[i]
				j := slices.IndexFunc(t.Columns, func(c Column) bool { return c.Ordinal == m.Ordinal })
				if j < 0 {
					return artifact.ErrInvalid
				}
				t.Columns[j].Generated = &m.Rule
				selectedObjects[id] = i
			}
			continue
		case structure.Default:
			defaults[m.ID] = o.Key().ID(s.Source)
		}
		s.Discovery.Database = append(s.Discovery.Database, o.Key())
		if !selected(s.Source.Schemas, m.Schema) {
			continue
		}
		o.Rule = &m.Rule
		if selectedParent {
			parent := &s.Objects[i]
			o.Dependencies = []Dependency{{Kind: "parent", ObjectID: parent.Key().ID(s.Source), TargetColumn: m.Ordinal}}
		} else {
			o.Features = append(o.Features, "unsupported_parent")
		}
		if ref := m.Rule.Reference; ref != nil {
			k := Key{Kind: "table", Schema: ref.Schema, Name: ref.Table}
			o.Dependencies = append(o.Dependencies, Dependency{Kind: "reference", ObjectID: k.ID(s.Source)})
		}
		if seq := m.Rule.Sequence; seq != nil {
			k := Key{Kind: "sequence", Schema: seq.Schema, Name: seq.Name}
			o.Dependencies = append(o.Dependencies, Dependency{Kind: "sequence", ObjectID: k.ID(s.Source)})
		}
		selectedObjects[id] = len(s.Objects)
		s.Objects = append(s.Objects, o)
	}
	seqs, err := ReadPostgresSequences(ctx, tx, "")
	if err != nil {
		return err
	}
	for _, seq := range seqs {
		i, ok := relations[seq.ID]
		if !ok {
			continue
		}
		o := &s.Objects[i]
		o.Generator = &seq.Generator
		if !seq.Readable {
			s.gap(o.PostgresName(), "sequence_state_not_visible")
		}
		if owner := seq.Owner; owner != nil {
			k := Key{Kind: "table", Schema: owner.Schema, Name: owner.Table}
			o.Dependencies = append(o.Dependencies, Dependency{Kind: "owner", ObjectID: k.ID(s.Source)})
		}
	}
	err = each(ctx, tx, `SELECT DISTINCT d.refobjid::bigint, d.classid='pg_attrdef'::regclass, d.objid::bigint
 FROM pg_depend d JOIN pg_class c ON c.oid=d.refobjid AND c.relkind='S'
 WHERE d.refclassid='pg_class'::regclass`, func(r *sql.Rows) error {
		var seq, ref int64
		var isDefault bool
		if err := r.Scan(&seq, &isDefault, &ref); err != nil {
			return err
		}
		if i, ok := relations[seq]; ok {
			o := &s.Objects[i]
			if !isDefault || defaults[ref] == "" || o.Generator == nil {
				o.Features = append(o.Features, "unverified_sequence_consumer")
			} else {
				o.Generator.Uses = append(o.Generator.Uses, defaults[ref])
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err = s.postgresViews(ctx, tx, relations, selectedObjects); err != nil {
		return err
	}
	// Use catalog dependencies for routine calls even when the grammar rejects
	// the expression. A parser failure cannot erase an excluded dependency.
	return each(ctx, tx, `SELECT CASE d.classid WHEN 'pg_constraint'::regclass THEN 'constraint'
 WHEN 'pg_attrdef'::regclass THEN 'attrdef' WHEN 'pg_rewrite'::regclass THEN 'rewrite' ELSE 'index' END,
 d.objid::bigint,n.nspname,format('%I(%s)',p.proname,pg_get_function_identity_arguments(p.oid))
 FROM pg_depend d JOIN pg_proc p ON d.refclassid='pg_proc'::regclass AND d.refobjid=p.oid
 JOIN pg_namespace n ON n.oid=p.pronamespace WHERE d.classid IN
 ('pg_constraint'::regclass,'pg_attrdef'::regclass,'pg_rewrite'::regclass,'pg_class'::regclass) AND `+pgUserSchema, func(r *sql.Rows) error {
		var id pgID
		k := Key{Kind: "routine"}
		if err := r.Scan(&id.class, &id.oid, &k.Schema, &k.Name); err != nil {
			return err
		}
		if i, ok := selectedObjects[id]; ok {
			o := &s.Objects[i]
			o.Dependencies = append(o.Dependencies, Dependency{Kind: "routine", ObjectID: k.ID(s.Source)})
		}
		return nil
	})
}

func (s *Snapshot) postgresViews(ctx context.Context, tx *sql.Tx, relations map[int64]int, objects map[pgID]int) error {
	err := each(ctx, tx, `SELECT c.oid::bigint,r.oid::bigint,pg_get_viewdef(c.oid,true),
 c.reloptions IS NULL AND NOT EXISTS(SELECT 1 FROM pg_rewrite extra WHERE extra.ev_class=c.oid AND extra.oid<>r.oid)
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_rewrite r ON r.ev_class=c.oid AND r.rulename='_RETURN'
 WHERE c.relkind='v' AND `+pgUserSchema, func(r *sql.Rows) error {
		var oid, rewrite int64
		var text string
		var plain bool
		if err := r.Scan(&oid, &rewrite, &text, &plain); err != nil {
			return err
		}
		if i, ok := relations[oid]; ok {
			o := &s.Objects[i]
			objects[pgID{"rewrite", rewrite}] = i
			if plain {
				o.Features = slices.DeleteFunc(o.Features, func(f string) bool { return f == "rules" })
			}
			o.DefinitionDigest = artifact.SHA256([]byte(text))
			v := sqlsyntax.FreezeView(sqlsyntax.Source{Dialect: sqlsyntax.PostgreSQL, ID: o.Key().ID(s.Source), SQL: text})
			o.View = &v
		}
		return nil
	})
	if err != nil {
		return err
	}
	return each(ctx, tx, `SELECT d.objid::bigint,n.nspname,c.relname,c.relkind::text,d.refobjsubid
 FROM pg_depend d JOIN pg_rewrite r ON d.classid='pg_rewrite'::regclass AND d.objid=r.oid
 JOIN pg_class c ON d.refclassid='pg_class'::regclass AND d.refobjid=c.oid
 JOIN pg_namespace n ON n.oid=c.relnamespace WHERE d.refobjid<>r.ev_class`, func(r *sql.Rows) error {
		var id int64
		var k Key
		var kind string
		var ordinal int
		if err := r.Scan(&id, &k.Schema, &k.Name, &kind, &ordinal); err != nil {
			return err
		}
		if i, ok := objects[pgID{"rewrite", id}]; ok {
			k.Kind = map[string]string{"r": "table", "p": "table", "v": "view", "S": "sequence", "m": "materialized_view", "f": "foreign_table"}[kind]
			o := &s.Objects[i]
			o.Dependencies = append(o.Dependencies, Dependency{Kind: "expression", ObjectID: k.ID(s.Source), TargetColumn: ordinal})
		}
		return nil
	})
}
