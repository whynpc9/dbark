package catalog

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/structure"
)

// Read the normalized catalog fields, including the backing index of each
// key. The query order is the key ordinal, never column_id or index_column_id.
const indexesSQL = `
SELECT i.object_id, i.name, i.is_primary_key, i.is_unique_constraint, COALESCE(k.is_system_named,0),
 i.type_desc,i.is_unique,i.is_disabled,i.ignore_dup_key,i.is_hypothetical,i.has_filter,COALESCE(i.filter_definition,N''),
 COALESCE(c.name,N''),COALESCE(ic.key_ordinal,0),COALESCE(ic.is_included_column,0),COALESCE(ic.is_descending_key,0)
FROM sys.indexes i
LEFT JOIN sys.key_constraints k ON k.parent_object_id=i.object_id AND k.unique_index_id=i.index_id
LEFT JOIN sys.index_columns ic ON ic.object_id=i.object_id AND ic.index_id=i.index_id
LEFT JOIN sys.columns c ON c.object_id=ic.object_id AND c.column_id=ic.column_id
WHERE i.index_id>0 AND i.name IS NOT NULL
ORDER BY i.object_id,i.index_id,ic.key_ordinal,ic.index_column_id`

const foreignSQL = `
SELECT f.object_id,f.is_system_named,f.is_disabled,f.is_not_trusted,f.is_not_for_replication,
 sc.name,t.name,f.delete_referential_action_desc,f.update_referential_action_desc,
 a.name,b.name,k.constraint_column_id
FROM sys.foreign_keys f JOIN sys.foreign_key_columns k ON k.constraint_object_id=f.object_id
JOIN sys.columns a ON a.object_id=k.parent_object_id AND a.column_id=k.parent_column_id
JOIN sys.columns b ON b.object_id=k.referenced_object_id AND b.column_id=k.referenced_column_id
JOIN sys.tables t ON t.object_id=k.referenced_object_id JOIN sys.schemas sc ON sc.schema_id=t.schema_id
ORDER BY f.object_id,k.constraint_column_id`

const expressionsSQL = `
SELECT d.object_id,d.is_system_named,0,0,0,c.name,d.definition,c.rule_object_id
 FROM sys.default_constraints d JOIN sys.columns c ON c.object_id=d.parent_object_id AND c.column_id=d.parent_column_id
UNION ALL
SELECT object_id,is_system_named,is_disabled,is_not_trusted,is_not_for_replication,N'',definition,0
 FROM sys.check_constraints`

const computedSQL = `
SELECT object_id,column_id,name,definition,is_persisted,
 COALESCE(COLUMNPROPERTY(object_id,name,'IsDeterministic'),0),
 COALESCE(COLUMNPROPERTY(object_id,name,'IsPrecise'),0)
FROM sys.computed_columns`

func (s *Snapshot) structures(ctx context.Context, conn *sql.Conn, inScope map[int]int, version int) error {
	children := make(map[Key]*Object)
	for i := range s.Objects {
		o := &s.Objects[i]
		if o.Parent != "" {
			children[o.Key()] = o
		}
	}
	if err := each(ctx, conn, indexesSQL, func(row *sql.Rows) error {
		var id, pos int
		var name, filter string
		var primary, constraint, system, hypothetical, included bool
		var d structure.Rule
		var key structure.Key
		if err := row.Scan(&id, &name, &primary, &constraint, &system, &d.Method, &d.Unique, &d.Disabled,
			&d.IgnoreDuplicate, &hypothetical, &d.Filter, &filter, &key.Name, &pos, &included, &key.Descending); err != nil {
			return err
		}
		index, ok := inScope[id]
		if !ok {
			return nil
		}
		parent := &s.Objects[index]
		var dst **structure.Rule
		if primary {
			d.Kind, dst = structure.Primary, &parent.PrimaryIndex
		} else {
			d.Kind = structure.Index
			if constraint {
				d.Kind = structure.Unique
			}
			o := children[Key{parent.Schema, d.Kind, parent.Name, name}]
			if o == nil {
				s.gap(parent.Qualified(), "index_not_visible")
				return nil
			}
			o.SystemNamed, dst = system, &o.Rule
			if !constraint && o.Rule == nil {
				o.Dependencies = append(o.Dependencies, Dependency{Kind: "parent", ObjectID: parent.Key().ID(s.Source)})
			}
		}
		if *dst == nil {
			if d.Unique {
				d.Nulls = structure.NotDistinct
			}
			if d.Filter {
				d.Parse(filter)
				if filter == "" {
					s.gap(parent.Qualified(), "filter_not_visible")
				}
			}
			if hypothetical {
				d.Rejected = "hypothetical_index"
			}
			*dst = &d
		}
		rule := *dst
		switch {
		case included:
			rule.Include = append(rule.Include, key.Name)
		case pos != len(rule.Keys)+1 || key.Name == "":
			rule.Rejected = "special_index_key"
		default:
			rule.Keys = append(rule.Keys, key)
		}
		return nil
	}); err != nil {
		return err
	}

	if err := each(ctx, conn, foreignSQL, func(row *sql.Rows) error {
		var id, pos int
		var system bool
		var key, referenced string
		d := structure.Rule{Kind: structure.Foreign}
		ref := structure.Reference{Match: "SIMPLE"}
		if err := row.Scan(&id, &system, &d.Disabled, &d.Untrusted, &d.NotForReplication,
			&ref.Schema, &ref.Table, &ref.Delete, &ref.Update, &key, &referenced, &pos); err != nil {
			return err
		}
		if index, ok := inScope[id]; ok {
			o := &s.Objects[index]
			if o.Rule == nil {
				ref.Delete = strings.ReplaceAll(ref.Delete, "_", " ")
				ref.Update = strings.ReplaceAll(ref.Update, "_", " ")
				d.Reference = &ref
				o.SystemNamed, o.Rule = system, &d
			}
			if pos != len(o.Rule.Keys)+1 {
				s.gap(o.Qualified(), "foreign_key_not_visible")
			}
			o.Rule.Keys = append(o.Rule.Keys, structure.Key{Name: key})
			o.Rule.Reference.Columns = append(o.Rule.Reference.Columns, referenced)
		}
		return nil
	}); err != nil {
		return err
	}

	if err := each(ctx, conn, expressionsSQL, func(row *sql.Rows) error {
		var id, legacyRule int
		var system bool
		var d structure.Rule
		var def sql.NullString
		if err := row.Scan(&id, &system, &d.Disabled, &d.Untrusted, &d.NotForReplication, &d.Column, &def, &legacyRule); err != nil {
			return err
		}
		if index, ok := inScope[id]; ok {
			o := &s.Objects[index]
			d.Kind = o.Kind
			if version < GeneratorVersion || !d.SequenceDefault(def.String) {
				if version == PrereqVersion {
					d.ParseCalls(def.String)
				} else {
					d.Parse(def.String)
				}
			}
			if legacyRule != 0 {
				d.Rejected = "bound_rule"
			}
			if !def.Valid {
				s.gap(o.Qualified(), "expression_not_visible")
			}
			// The parsed tree (or opaque rejection digest) already pins the
			// definition independently of formatting.
			o.SystemNamed, o.Rule, o.DefinitionDigest = system, &d, ""
		}
		return nil
	}); err != nil {
		return err
	}

	if err := each(ctx, conn, computedSQL, func(row *sql.Rows) error {
		var id, ordinal int
		var def sql.NullString
		d := structure.Rule{Kind: structure.Generated}
		if err := row.Scan(&id, &ordinal, &d.Column, &def, &d.Persisted, &d.Deterministic, &d.Precise); err != nil {
			return err
		}
		if index, ok := inScope[id]; ok {
			o := &s.Objects[index]
			for j := range o.Columns {
				c := &o.Columns[j]
				if c.Ordinal == ordinal && c.Name == d.Column {
					if !def.Valid {
						s.gap(o.Qualified(), "expression_not_visible")
					}
					if version == PrereqVersion {
						d.ParseCalls(def.String)
					} else {
						d.Parse(def.String)
					}
					c.Generated = &d
					return nil
				}
			}
			s.gap(o.Qualified(), "computed_column_not_visible")
		}
		return nil
	}); err != nil {
		return err
	}

	for _, o := range s.Objects {
		switch o.Kind {
		case structure.Foreign, structure.Check, structure.Unique, structure.Index, structure.Default:
			if o.Parent != "" && o.Rule == nil {
				s.gap(o.Qualified(), "constraint_not_visible")
			}
		case "table":
			if len(o.PrimaryKey) > 0 && o.PrimaryIndex == nil {
				s.gap(o.Qualified(), "primary_key_not_visible")
			}
			for _, c := range o.Columns {
				if slices.Contains(c.Features, "computed") && c.Generated == nil {
					s.gap(o.Qualified(), "computed_column_not_visible")
				}
			}
		}
	}
	return nil
}
