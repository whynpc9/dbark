package catalog

import (
	"context"
	"database/sql"

	"github.com/whynpc9/dbark/internal/artifact"
)

// OIDs on user columns are only candidates. No value in an integer or oid
// column establishes ownership of a pg_largeobject, even if the number matches.
type PostgresType struct {
	Family       string `json:"family"`
	Modifier     int    `json:"type_modifier"`
	Extension    string `json:"extension,omitempty"`
	Element      string `json:"base_or_element_type,omitempty"`
	Dimensions   int    `json:"declared_dimensions,omitempty"`
	Semantics    string `json:"semantics,omitempty"`
	OIDCandidate bool   `json:"large_object_reference_candidate,omitempty"`
}

var pgSemantics = map[string]string{
	"array":        "element_type_order_dimensions_lower_bounds_and_null_elements",
	"range":        "subtype_order_inclusive_exclusive_empty_and_unbounded_endpoints",
	"multirange":   "ordered_disjoint_ranges_subtype_bounds_empty_and_unbounded_endpoints",
	"enum":         "labels_order_comparison_and_casts",
	"domain":       "base_type_default_nullability_checks_and_casts",
	"composite":    "ordered_named_fields_types_nulls_and_dependencies",
	"extension":    "extension_version_dependencies_casts_and_operators",
	"user_defined": "definition_dependencies_casts_and_operators",
	"oid":          "object_identifier_only_reference_mapping_required",
}

type PostgresEdge struct {
	Parent     string `json:"parent_id"`
	Child      string `json:"child_id"`
	Position   int    `json:"parent_position"`
	Partition  bool   `json:"partition"`
	Definition string `json:"definition_digest"`
}

func (s *Snapshot) postgresHierarchy(ctx context.Context, tx *sql.Tx, tables map[int64]int) error {
	// Include both end points even across a schema filter. The planner
	// refuses a partial hierarchy. Raw bounds can contain sensitive literals.
	return each(ctx, tx, `SELECT p.oid::bigint,pn.nspname,p.relname,c.oid::bigint,cn.nspname,c.relname,
		i.inhseqno,c.relispartition,i.inhdetachpending,COALESCE(pg_get_partkeydef(p.oid),''),
		COALESCE(pg_get_expr(c.relpartbound,c.oid),'')
		FROM pg_inherits i JOIN pg_class p ON p.oid=i.inhparent JOIN pg_class c ON c.oid=i.inhrelid
		JOIN pg_namespace pn ON pn.oid=p.relnamespace JOIN pg_namespace cn ON cn.oid=c.relnamespace
		WHERE p.relkind IN ('r','p') AND c.relkind IN ('r','p','f') ORDER BY p.oid,c.oid`, func(r *sql.Rows) error {
		var parent, child int64
		a, b := Key{Kind: "table"}, Key{Kind: "table"}
		var edge PostgresEdge
		var pending bool
		var key, bound string
		if err := r.Scan(&parent, &a.Schema, &a.Name, &child, &b.Schema, &b.Name, &edge.Position, &edge.Partition, &pending, &key, &bound); err != nil {
			return err
		}
		edge.Parent, edge.Child = a.ID(s.Source), b.ID(s.Source)
		edge.Definition, _ = artifact.Hash([]string{key, bound})
		for _, oid := range []int64{parent, child} {
			if index, ok := tables[oid]; ok {
				o := &s.Objects[index]
				o.Hierarchy = append(o.Hierarchy, edge)
				if pending {
					s.gap(o.PostgresName(), "partition_detach_pending")
				}
			}
		}
		return nil
	})
}

type PostgresLargeObject struct {
	OID   int64  `json:"oid"`
	Bytes *int64 `json:"content_bytes,omitempty"`
}

// Large objects are database-wide and can exist without any referencing
// column. Account for sparse pages and zero-length objects without copying
// their content into the inventory or guessing a business reference.
func (s *Snapshot) postgresLargeObjects(ctx context.Context, tx *sql.Tx) error {
	var readable bool
	if err := tx.QueryRowContext(ctx, `SELECT has_table_privilege('pg_catalog.pg_largeobject','SELECT')`).Scan(&readable); err != nil {
		return err
	}
	q := `SELECT oid::bigint,NULL::bigint FROM pg_largeobject_metadata ORDER BY oid`
	if readable {
		q = `SELECT m.oid::bigint, COALESCE((SELECT pageno::bigint*(current_setting('block_size')::int/4)+octet_length(data)
			FROM pg_largeobject WHERE loid=m.oid ORDER BY pageno DESC LIMIT 1),0)
			FROM pg_largeobject_metadata m ORDER BY m.oid`
	}
	if err := each(ctx, tx, q, func(r *sql.Rows) error {
		var lo PostgresLargeObject
		if err := r.Scan(&lo.OID, &lo.Bytes); err != nil {
			return err
		}
		s.Discovery.LargeObjects = append(s.Discovery.LargeObjects, lo)
		return nil
	}); err != nil {
		return err
	}
	if !readable && len(s.Discovery.LargeObjects) > 0 {
		s.gap(s.Source.Database, "large_object_content_not_visible")
	}
	return nil
}
