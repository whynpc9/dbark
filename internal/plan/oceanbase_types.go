package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/value"
)

func oceanMapping(c catalog.Column, rules string) Mapping {
	pg := rules == PostgresOceanBaseRules
	m := Mapping{Column: c.Ordinal, Source: c.Type, Rules: rules, Encoding: value.Version, LossPolicy: "exact_only", Read: "native", Bind: "native", Preflight: "integer_range", Decision: Blocked}
	if pg {
		m.Encoding = value.PostgresVersion
	}
	t, err := value.Describe(c)
	if err != nil || (c.Postgres != nil) != pg {
		return m
	}
	m.Canonical = t
	switch t.Kind {
	case "int":
		m.Target = strings.ToUpper(c.Type)
	case "uint":
		m.Target = "TINYINT UNSIGNED"
	case "bool":
		m.Target, m.Bind, m.Preflight = "TINYINT(1)", "zero_or_one", "boolean"
	case "decimal", "money", "smallmoney", "pg_numeric":
		p, s := max(c.Precision, c.Precision-c.Scale, c.Scale), max(c.Scale, 0)
		if p < 1 || p > profile.OceanBasePrecision || s > profile.OceanBaseScale {
			return m
		}
		m.Target, m.Read, m.Bind, m.Preflight = fmt.Sprintf("DECIMAL(%d,%d)", p, s), "decimal_text", "decimal_text", "finite_exact_decimal"
		if pg {
			m.Narrowing = true
			m.Behavior = []string{"no_numeric_nan_or_infinity"}
		} else if t.Kind != "decimal" {
			m.Read = "money_text_style_2"
			m.Behavior = []string{"wider_decimal_range"}
		}
	case "fixed_text", "text":
		m.Bind, m.Preflight = "utf8mb4", "utf8_no_trim"
		if pg && (c.Type == "text" || c.MaxBytes == -1) {
			m.Target = "LONGTEXT"
		} else {
			if t.Width > 16383 || !pg && c.MaxBytes > 8000 {
				return m
			}
			m.Target = fmt.Sprintf("VARCHAR(%d)", t.Width)
		}
		if !pg {
			m.Read = "strict_utf16"
			m.Behavior = []string{t.Unit + "_to_characters", "utf8mb4_binary_collation"}
			if t.Kind == "fixed_text" {
				m.Behavior = append(m.Behavior, "fixed_to_variable_preserve_existing_padding")
			}
		} else {
			m.Behavior = []string{"utf8mb4_binary_collation_pad_space"}
		}
	case "binary", "varbinary", "rowversion":
		m.Bind, m.Preflight = "binary", "exact_bytes"
		switch {
		case pg:
			m.Target, m.Read = "LONGBLOB", "network_hex"
		case t.Kind == "rowversion":
			m.Target = "BINARY(8)"
			m.Behavior = []string{"historical_rowversion_only"}
		case c.MaxBytes > 8000:
			return m
		default:
			m.Target = fmt.Sprintf("VARBINARY(%d)", t.Width)
			if t.Kind == "binary" {
				m.Behavior = []string{"fixed_to_variable_preserve_existing_padding"}
			}
		}
	case "uuid":
		m.Target, m.Read, m.Bind, m.Preflight = "BINARY(16)", "uuid_text", "binary", "network_uuid"
		if pg {
			m.Read = "network_hex"
		}
		m.Behavior = []string{"uuid_network_bytes_no_native_uuid_type"}
	case "datetimeoffset":
		// MySQL-mode TIMESTAMP cannot preserve the originating offset or
		// 100 ns ticks. A fixed ISO representation carries both.
		m.Target, m.Bind, m.Preflight = "VARCHAR(33)", "iso_offset_7", "calendar_fraction_utc_offset"
		m.Behavior = []string{"offset_and_seven_fractional_digits_as_text_no_temporal_operators"}
	case "date", "time", "local_datetime", "pg_timestamp", "pg_time", "pg_timestamptz":
		scale := min(c.Scale, 6)
		m.Target, m.Bind, m.Preflight = fmt.Sprintf("DATETIME(%d)", scale), "civil_text", "year_1000_to_9999_exact_microseconds"
		if pg {
			m.Read = "iso_utc_text"
		}
		switch c.Type {
		case "date":
			m.Target = "DATE"
		case "time":
			m.Target = fmt.Sprintf("TIME(%d)", scale)
			m.Preflight = "civil_clock_exact_microseconds"
		case "timestamptz":
			m.Behavior = []string{"utc_instant_as_datetime"}
		case "datetime", "smalldatetime":
			m.Behavior = []string{"legacy_rounding_not_reproduced"}
		}
		if pg || c.Type == "date" || c.Type == "datetime2" {
			m.Narrowing = true
			m.Behavior = append(m.Behavior, "finite_common_civil_range")
		}
		if c.Scale > 6 {
			m.Narrowing = true
			m.Behavior = append(m.Behavior, "microsecond_precision")
		}
	default:
		return m
	}
	m.Decision = Auto
	if len(m.Behavior) > 0 {
		m.Decision = OverrideRequired
	}
	return m
}

func oceanObject(o Entry, rules string) (string, []Mapping, []string) {
	if o.Conversion != nil || o.Rule != nil {
		return "", nil, nil
	}
	pg := rules == PostgresOceanBaseRules
	if o.Kind != "table" || o.Names == nil || len(o.Names.Columns) != len(o.Columns) || len(o.Columns) == 0 || o.Layout == nil || o.Layout.Rules != rules ||
		o.Direct != nil || o.HasGenerator() || o.Counter != nil || o.View != nil ||
		pg && (!pgTableFeatures(o, rules) || o.DefinitionDigest == "" || len(o.Dependencies) > 0) ||
		!pg && slices.ContainsFunc(o.Dependencies, func(d catalog.Dependency) bool { return d.Kind != "expression" || d.ObjectID != o.StableID }) {
		return "", nil, []string{"unsupported_table_feature"}
	}
	var features []string
	if !pg {
		features = o.Features
	}
	members, reasons := o.Layout.table(features)
	var fields []string
	var mappings []Mapping
	key := ""
	for i, c := range o.Physical().Columns {
		source := o.Columns[i]
		m := oceanMapping(source, rules)
		if !o.Writable(c.Ordinal) {
			m.Bind = "generated_read_only"
		}
		mappings = append(mappings, m)
		if m.Decision == Blocked {
			reasons = append(reasons, fmt.Sprintf("column_%d_unsupported_%s", c.Ordinal, c.Type))
			continue
		}
		if !pg {
			c = storedFeatures(c)
		}
		typ, ok := o.Layout.postgresColumn(c, m.Target)
		if !ok {
			reasons = append(reasons, fmt.Sprintf("column_%d_unsupported_declaration", c.Ordinal))
			continue
		}
		if c.Generated != nil {
			// On 4.3.5.6 the generated-expression parser treats double
			// quotes as strings, even when the outer session is ANSI_QUOTES.
			typ = strings.ReplaceAll(typ, "\"", "`")
		}
		def := quote(c.Name) + " " + typ
		if !c.Nullable {
			def += " NOT NULL"
		}
		if m.Canonical.Kind == "bool" {
			def += " CHECK (" + quote(c.Name) + " IN (0,1))"
		}
		fields = append(fields, def)
		if len(o.PrimaryKey) == 1 && source.Name == o.PrimaryKey[0] && !c.Nullable && integerColumn(source) {
			key = quote(c.Name)
		}
	}
	if len(o.PrimaryKey) > 1 && pg && o.Spool {
		key = structure.ColumnSQL(o.Physical().PrimaryKey)
	}
	if key == "" && (!o.Spool || len(o.PrimaryKey) != 0) {
		reasons = append(reasons, "integer_primary_key_or_table_spool_required")
	}
	if !slices.ContainsFunc(o.Columns, func(c catalog.Column) bool { return o.Writable(c.Ordinal) }) {
		reasons = append(reasons, "no_writable_columns")
	}
	if len(reasons) > 0 {
		return "", mappings, reasons
	}
	if key != "" {
		fields = append(fields, "PRIMARY KEY ("+key+")")
	}
	fields = append(fields, members...)
	for _, it := range o.Layout.Items {
		if d := it.Rule; d.Kind == structure.Index {
			what := "INDEX "
			if d.Unique {
				what = "UNIQUE INDEX "
			}
			fields = append(fields, what+quote(it.Name)+" ("+structure.KeySQL(d.Keys)+")")
		}
	}
	return "CREATE TABLE " + o.TargetName + " (\n  " + strings.Join(fields, ",\n  ") + "\n) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;\n", mappings, nil
}
