package catalog

import (
	"context"
	"database/sql"
	"slices"
)

// Generator contains only declarations. SQL Server allows decimal(38,0)
// here, including values outside int64. Keep exact decimal text even for
// blocked objects. Current allocations belong exclusively in capture.
type Generator struct {
	Owner             *SequenceOwner `json:"postgresql_owner,omitempty"`
	Type              string         `json:"type"`
	Column            int            `json:"identity_column_ordinal,omitempty"`
	Start             string         `json:"start"`
	Increment         string         `json:"increment"`
	Minimum           string         `json:"minimum,omitempty"`
	Maximum           string         `json:"maximum,omitempty"`
	Cycle             bool           `json:"cycle"`
	Cached            bool           `json:"cached"`
	CacheSize         *int64         `json:"cache_size,omitempty"`
	NotForReplication bool           `json:"not_for_replication,omitempty"`
	// Referencing IDs cover the whole visible database, even an excluded
	// schema. Each default is its own object, including on the same table.
	Uses []string `json:"referencing_objects,omitempty"`
}

const identitiesSQL = `SELECT object_id,column_id,CONVERT(varchar(42),seed_value),
 CONVERT(varchar(42),increment_value),is_not_for_replication
 FROM sys.identity_columns`

const sequencesSQL = `SELECT s.object_id,COALESCE(TYPE_NAME(s.user_type_id),N''),
 CONVERT(varchar(42),s.start_value),CONVERT(varchar(42),s.increment),
 CONVERT(varchar(42),s.minimum_value),CONVERT(varchar(42),s.maximum_value),
 s.is_cycling,s.is_cached,s.cache_size,
 COALESCE(HAS_PERMS_BY_NAME(QUOTENAME(SCHEMA_NAME(s.schema_id))+N'.'+QUOTENAME(s.name),'OBJECT','VIEW DEFINITION'),0),
 CASE WHEN s.system_type_id<>s.user_type_id THEN 1 ELSE 0 END
 FROM sys.sequences s`

func (s *Snapshot) generators(ctx context.Context, conn *sql.Conn, byID map[int]Key, inScope map[int]int) error {
	var identities, sequences bool
	for _, o := range s.Objects {
		sequences = sequences || o.Kind == "sequence"
		identities = identities || o.Kind == "table" && slices.ContainsFunc(o.Columns, func(c Column) bool { return slices.Contains(c.Features, "identity") })
	}
	if identities {
		if err := each(ctx, conn, identitiesSQL, func(r *sql.Rows) error {
			var id int
			var g Generator
			if err := r.Scan(&id, &g.Column, &g.Start, &g.Increment, &g.NotForReplication); err != nil {
				return err
			}
			if idx, ok := inScope[id]; ok {
				o := &s.Objects[idx]
				for _, c := range o.Columns {
					if c.Ordinal == g.Column && slices.Contains(c.Features, "identity") && o.Generator == nil {
						g.Type = c.Type
						o.Generator = &g
						return nil
					}
				}
				s.gap(o.Qualified(), "identity_column_not_visible")
			}
			return nil
		}); err != nil {
			return err
		}
		for _, o := range s.Objects {
			for _, c := range o.Columns {
				if o.Kind == "table" && slices.Contains(c.Features, "identity") && (o.Generator == nil || o.Generator.Column != c.Ordinal) {
					s.gap(o.Qualified(), "identity_not_visible")
				}
			}
		}
	}
	if !sequences {
		return nil
	}

	// SELECT on the catalog and VIEW DEFINITION on each sequence suffice.
	// UPDATE on a sequence permits allocation and must never be required.
	var readable, refs int
	if err := conn.QueryRowContext(ctx, `SELECT COALESCE(HAS_PERMS_BY_NAME('sys.sequences','OBJECT','SELECT'),0),
 COALESCE(HAS_PERMS_BY_NAME('sys.sql_expression_dependencies','OBJECT','SELECT'),0)`).Scan(&readable, &refs); err != nil {
		return err
	}
	if readable != 1 {
		s.gap(s.Source.Database, "sequence_state_not_visible")
		return nil
	}
	if err := each(ctx, conn, sequencesSQL, func(r *sql.Rows) error {
		var id, visible, alias int
		var g Generator
		if err := r.Scan(&id, &g.Type, &g.Start, &g.Increment, &g.Minimum, &g.Maximum, &g.Cycle, &g.Cached, &g.CacheSize, &visible, &alias); err != nil {
			return err
		}
		if idx, ok := inScope[id]; ok {
			o := &s.Objects[idx]
			o.Generator = &g
			if alias != 0 {
				o.Features = append(o.Features, "alias_type")
			}
			if visible != 1 || g.Type == "" {
				s.gap(o.Qualified(), "sequence_definition_not_visible")
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, o := range s.Objects {
		if o.Kind == "sequence" && o.Generator == nil {
			s.gap(o.Qualified(), "sequence_not_visible")
		}
	}
	if refs != 1 {
		s.gap(s.Source.Database, "sequence_references_not_visible")
		return nil
	}
	return each(ctx, conn, `SELECT DISTINCT d.referenced_id,d.referencing_id FROM sys.sql_expression_dependencies d
 JOIN sys.sequences s ON d.referenced_id=s.object_id WHERE d.referenced_class=1`, func(r *sql.Rows) error {
		var seq, ref int
		if err := r.Scan(&seq, &ref); err != nil {
			return err
		}
		idx, ok := inScope[seq]
		if !ok {
			return nil
		}
		o := &s.Objects[idx]
		if k, ok := byID[ref]; ok && o.Generator != nil {
			o.Generator.Uses = append(o.Generator.Uses, k.ID(s.Source))
		} else {
			s.gap(o.Qualified(), "sequence_reference_not_visible")
		}
		return nil
	})
}
