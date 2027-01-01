package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/value"
)

const KingbaseTypesRules = "postgresql_kingbasees_types_v2"

const KingbaseStructureRules = "postgresql_kingbasees_structure_v3"

func IsKingbaseTyped(rules string) bool {
	return rules == KingbaseTypesRules || KingbaseStructure(rules)
}

func IsKingbase(rules string) bool { return rules == KingbaseRules || IsKingbaseTyped(rules) }

func (c Contract) CanonicalVersion() string {
	if PostgresTypes(c.Rules) {
		return value.PostgresVersion
	}
	return value.Version
}

func KingbaseStructureVerified(r profile.Report) bool {
	t := kingbaseTarget("", r, KingbaseStructureRules)
	return len(t.Missing) == 0 && len(t.Unsupported) == 0
}

func KingbaseTypesVerified(r profile.Report) bool {
	t := kingbaseTarget("", r, KingbaseTypesRules)
	return len(t.Missing) == 0 && len(t.Unsupported) == 0
}

// KES V009R002 pg mode accepts 0 <= scale <= precision <= 1000.
// Widen only after approval, without ever rounding a captured value.
// An unconstrained numeric has modifier -1 and is not NUMERIC(0,0).
func KingbaseNumeric(c catalog.Column) (precision, scale int) {
	precision, scale = max(c.Precision, c.Precision-c.Scale, c.Scale), max(c.Scale, 0)
	if precision > 1000 {
		return 0, 0
	}
	return precision, scale
}

func pgDeclaration(c catalog.Column) string {
	switch c.Type {
	case "numeric":
		p, s := KingbaseNumeric(c)
		if p == 0 {
			return "NUMERIC"
		}
		return fmt.Sprintf("NUMERIC(%d,%d)", p, s)
	case "time", "timestamp", "timestamptz":
		name := strings.ToUpper(c.Type)
		if c.Postgres.Modifier == -1 {
			return name
		}
		return fmt.Sprintf("%s(%d)", name, c.Scale)
	case "date", "text", "uuid", "bytea", "json", "jsonb":
		return strings.ToUpper(c.Type)
	}
	return ""
}

func postgresBind(c catalog.Column, bind string) string {
	switch c.Type {
	case "bytea":
		return "decode(" + bind + ",'hex')"
	case "date", "numeric", "time", "timestamp", "timestamptz", "uuid", "json", "jsonb":
		return bind + "::" + strings.ToLower(pgDeclaration(c))
	}
	return bind
}

func pgMapping(c catalog.Column, m Mapping) Mapping {
	m.Target = pgDeclaration(c)
	switch c.Type {
	case "numeric":
		m.Read, m.Bind, m.Preflight = "decimal_text", "parameter_numeric_cast", "exact_numeric_or_nan_no_infinities"
	case "time", "timestamp", "timestamptz":
		m.Read, m.Bind, m.Preflight = "iso_utc_text", "parameter_temporal_cast", "finite_microseconds"
	case "text":
		m.Preflight = "utf8_empty_distinct_from_null"
	case "bytea", "uuid":
		m.Read, m.Bind, m.Preflight = "network_hex", "parameter_hex", "exact_bytes"
	case "json":
		m.Read, m.Bind, m.Preflight = "original_json_text", "parameter_json_cast", "exact_utf8_lexemes"
	case "jsonb":
		m.Read, m.Bind, m.Preflight = "native_jsonb_text", "parameter_jsonb_cast", "native_sorted_keys_last_duplicate_exact_decimal_and_text_readback"
	}
	return m
}

func (c Contract) postgresChanges(entries []Entry) bool {
	p := structurePlanner{contract: c, requests: map[slot]config.StructureApproval{}}
	for _, a := range c.Policy.StructureApprovals {
		p.requests[slot{a.ObjectID, a.Column}] = a
	}
	included := map[string]bool{}
	for _, o := range entries {
		if o.Kind == "table" && o.Decision != Excluded {
			included[o.StableID] = true
		}
	}
	for i := range entries {
		o := &entries[i]
		if o.Kind != "table" || o.Decision == Excluded {
			continue
		}
		if c.Rules == PostgresDM8Rules && !pgTableFeatures(*o, c.Rules) {
			o.refuse("unsupported_table_feature")
		}
		o.Spool = (len(o.PrimaryKey) == 0 || (c.Rules == KingbaseStructureRules || IsOceanBase(c.Rules)) && len(o.PrimaryKey) > 1) && c.Policy.NoStableKey == "table_spool"
		if len(o.Hierarchy) > 0 || slices.Contains(o.Features, "partition_root") {
			for _, edge := range o.Hierarchy {
				if !included[edge.Parent] || !included[edge.Child] {
					o.refuse("partial_postgresql_hierarchy")
				}
			}
			p.change(o, 0, "flatten_hierarchy", "only_each_relation_once_no_parent_scan_inheritance_or_partition_routing", structure.Rule{})
		}
		for _, col := range o.Columns {
			if col.Type == "numeric" && (col.Scale < 0 || col.Scale > col.Precision) {
				p.change(o, col.Ordinal, "remap_numeric", "exact_values_future_scale_rounding_or_range_changes", structure.Rule{})
			}
		}
	}
	if c.postgresStructure() {
		p.tables = map[[2]string]*Entry{}
		p.layouts(entries)
	}
	for i := range entries {
		entries[i].BehaviorChanged = len(entries[i].Changes) > 0
	}
	return len(p.requests) == 0
}

func pgTableFeatures(o Entry, rules string) bool {
	if rules == KingbaseRules {
		return len(o.Features) == 0 && len(o.Hierarchy) == 0 && !o.Spool
	}
	for _, f := range o.Features {
		switch f {
		case "partition_root":
		case "partition", "inheritance":
			if len(o.Hierarchy) == 0 && !slices.Contains(o.Features, "partition_root") {
				return false
			}
		default:
			return false
		}
	}
	return true
}
