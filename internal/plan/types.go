package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/value"
)

// Mapping describes one exact-value route. SQL execution always renders
// from the typed source declaration, never from the strings in a plan file.
type Mapping struct {
	Column     int             `json:"column_ordinal"`
	Source     string          `json:"source_type"`
	Target     string          `json:"target_type"`
	Canonical  value.Type      `json:"canonical"`
	Encoding   string          `json:"encoding_version"`
	Read       string          `json:"source_read"`
	Bind       string          `json:"target_bind"`
	Preflight  string          `json:"capture_preflight"`
	Required   []string        `json:"required_capabilities,omitempty"`
	Behavior   []string        `json:"behavior_changes,omitempty"`
	Narrowing  bool            `json:"structural_narrowing,omitempty"`
	Rules      string          `json:"rules"`
	LossPolicy string          `json:"loss_policy"`
	Transform  *Transformation `json:"transformation,omitempty"`
	Decision   Decision        `json:"decision"`
}

func basicType(name string) bool {
	switch name {
	case "tinyint", "smallint", "int", "bigint", "decimal", "numeric", "char", "varchar", "nchar", "nvarchar":
		return true
	}
	return false
}

// OrderedIntegerKey recognizes only an exact, non-null, single-column
// integer primary key with the original native mapping on both sides.
// Older plans without a typed proof use the unordered comparison.
func (o Entry) OrderedIntegerKey() (int, bool) {
	if len(o.PrimaryKey) != 1 || o.Direct != nil || o.Spool || len(o.Mappings) != len(o.Columns) {
		return 0, false
	}
	for i, c := range o.Columns {
		if c.Name != o.PrimaryKey[0] || c.Nullable {
			continue
		}
		m := o.Mappings[i]
		want := mapping(o.Physical().Columns[i])
		if IsOceanBase(m.Rules) {
			want = oceanMapping(c, m.Rules)
		} else if m.Rules == PostgresDM8Rules {
			want = postgresDMMapping(c)
		} else if IsKingbase(m.Rules) {
			want = kingbaseMapping(c, m.Rules)
		}
		return i, (want.Canonical.Kind == "int" || want.Canonical.Kind == "uint") &&
			m.Column == c.Ordinal && m.Source == c.Type && m.Target == want.Target && m.Canonical == want.Canonical &&
			m.Read == want.Read && m.Bind == want.Bind && m.Decision == Auto && m.LossPolicy == "exact_only" && !m.Narrowing && m.Transform == nil
	}
	return 0, false
}

func mapping(c catalog.Column) Mapping {
	m := Mapping{Column: c.Ordinal, Source: c.Type, Encoding: value.Version, Rules: Rules, LossPolicy: "exact_only",
		Read: "native", Bind: "native", Preflight: "integer_range", Decision: Blocked}
	t, err := value.Describe(c)
	if err != nil {
		return m
	}
	m.Canonical = t
	if !basicType(c.Type) {
		m.Required = []string{"core_types_v2"}
	}
	switch c.Type {
	case "tinyint":
		m.Target = "SMALLINT CHECK (" + quote(c.Name) + " BETWEEN 0 AND 255)"
	case "smallint", "int", "bigint":
		m.Target = strings.ToUpper(c.Type)
	case "bit":
		m.Target, m.Bind, m.Preflight = "BIT", "zero_or_one", "boolean"
	case "numeric", "decimal", "money", "smallmoney":
		m.Target = fmt.Sprintf("DECIMAL(%d,%d)", t.Width, t.Scale)
		m.Read, m.Bind, m.Preflight = "decimal_text", "cast_decimal", "precision_scale_range"
		m.Required = append(m.Required, "exact_decimal", "max_decimal_precision")
		if t.Kind != "decimal" {
			m.Read = "money_text_style_2"
			m.Behavior = []string{"wider_decimal_range"}
		}
	case "real", "float":
		// DM8 REAL rejects the largest finite SQL Server REAL. Widen
		// exactly on write and require binary32 representability on read.
		m.Target, m.Bind, m.Preflight = "DOUBLE PRECISION", "ieee_binary64", "finite_exact_ieee"
		if c.Type == "real" {
			m.Behavior = []string{"binary32_to_binary64"}
		}
	case "char", "nchar", "varchar", "nvarchar":
		if c.MaxBytes > 8000 {
			return m
		}
		m.Target = fmt.Sprintf("%s(%d CHAR)", strings.ToUpper(strings.TrimPrefix(c.Type, "n")), t.Width)
		m.Read, m.Bind, m.Preflight = "strict_utf16", "utf8", "code_page_length_padding"
		m.Required = []string{"unicode", "empty_string"}
		m.Behavior = []string{t.Unit + "_to_characters"}
		if t.Kind == "fixed_text" {
			m.Narrowing = true
			m.Behavior = append(m.Behavior, "fixed_padding_requires_full_character_width")
		}
	case "binary", "varbinary":
		if c.MaxBytes > 8000 {
			return m
		}
		m.Target = fmt.Sprintf("%s(%d)", strings.ToUpper(c.Type), c.MaxBytes)
		m.Bind, m.Preflight = "raw_bytes", "byte_length"
		m.Required = append(m.Required, "binary", "empty_binary")
	case "uniqueidentifier":
		m.Target, m.Read, m.Bind, m.Preflight = "BINARY(16)", "uuid_text", "network_bytes", "uuid_layout"
		m.Required = append(m.Required, "uuid", "binary")
		m.Behavior = []string{"binary_uuid_order"}
	case "timestamp", "rowversion":
		m.Target, m.Bind, m.Preflight = "BINARY(8)", "raw_bytes", "eight_history_bytes"
		m.Required = append(m.Required, "binary")
		m.Behavior = []string{"historical_rowversion_only"}
	case "time":
		m.Target = fmt.Sprintf("TIME(%d)", min(c.Scale, 6))
		m.Bind, m.Preflight = "cast_time", "clock_fraction"
		if c.Scale > 6 {
			m.Narrowing = true
			m.Behavior = []string{"microsecond_clock"}
		}
	case "date", "datetime", "smalldatetime", "datetime2", "datetimeoffset":
		m.Target = fmt.Sprintf("TIMESTAMP(%d)", c.Scale)
		m.Bind, m.Preflight = "to_timestamp_ff7", "calendar_fraction"
		m.Required = append(m.Required, "local_timestamp")
		switch c.Type {
		case "date":
			m.Target, m.Bind = "DATE", "cast_date"
		case "datetime", "smalldatetime":
			m.Behavior = []string{"legacy_rounding_not_reproduced"}
		case "datetimeoffset":
			m.Target += " WITH TIME ZONE"
			m.Bind, m.Preflight = "to_timestamp_tz_ff7", "calendar_fraction_utc_offset"
			m.Required = append(m.Required, "datetime_offset")
			m.Behavior = []string{"offset_minimum_minus_12_59"}
		}
		if c.Type != "datetime" && c.Type != "smalldatetime" {
			m.Narrowing = true
			m.Behavior = append(m.Behavior, "calendar_gap_1582_10_05_to_14")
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

// InlineOverhead reserves the row and column headers separately from
// payload. Capture charges the actual encoded lengths against the same cap.
func InlineOverhead(columns int) int64 { return 64 + 3*int64(columns) }

// FixedInline accounts for fixed slots even when the application supplied
// NULL. A nullable BINARY column can still consume the full declared width.
func FixedInline(c catalog.Column) int64 {
	switch c.Type {
	case "binary", "char":
		return int64(c.MaxBytes)
	case "nchar":
		return int64(c.MaxBytes / 2)
	case "varchar", "nvarchar", "varbinary":
		return 0
	case "decimal", "numeric", "money", "smallmoney":
		return 22
	case "date":
		return 3
	case "time":
		return 5
	case "datetime2":
		if c.Scale == 7 {
			return 36
		}
	case "datetimeoffset":
		if c.Scale == 7 {
			return 44
		}
		return 10
	case "tinyint", "smallint":
		return 2
	case "int":
		return 4
	case "uniqueidentifier":
		return 16
	case "bit":
		return 1
	}
	return 8
}

func maxInline(c catalog.Column) int64 {
	switch c.Type {
	case "varbinary":
		return int64(c.MaxBytes)
	case "nchar", "nvarchar":
		return 3 * int64(c.MaxBytes/2)
	case "char", "varchar":
		return 3 * int64(c.MaxBytes)
	}
	return FixedInline(c)
}

// Approval is per table and target. It acknowledges differences in future
// behavior only. No approval here can authorize changing a stored value.
func (o *Entry) mapTypes(target Target, approved []string, rules string) (bool, error) {
	columns := o.Physical().Columns
	mandatory := InlineOverhead(len(o.Columns))
	worst := mandatory
	for _, c := range columns {
		mandatory += FixedInline(c)
		if rules == PostgresDM8Rules && c.Type == "varchar" {
			worst += 4 * int64(c.MaxBytes)
		} else {
			worst += maxInline(c)
		}
	}
	// Even NULL consumes its fixed slot in capture. Only a row whose
	// minimum fits can be admitted subject to a value preflight.
	tooWide := target.InlineBytes > 0 && mandatory > target.InlineBytes
	for i, c := range columns {
		m := mapping(c)
		if rules == PostgresDM8Rules {
			m = postgresDMMapping(o.Columns[i])
		}
		if !o.Writable(c.Ordinal) {
			m.Bind = "generated_read_only"
		}
		m.Rules = rules
		if target.InlineBytes > 0 && worst > target.InlineBytes && m.Decision != Blocked {
			switch c.Type {
			case "binary", "varbinary", "char", "nchar", "varchar", "nvarchar":
				m.Narrowing = true
				m.Behavior = append(m.Behavior, "inline_row_budget")
				m.Decision = OverrideRequired
			}
		}
		if tooWide && FixedInline(c) > 0 ||
			slices.Contains(m.Required, "max_decimal_precision") && target.DecimalPrecision > 0 && int64(c.Precision) > target.DecimalPrecision {
			m.Decision = Blocked
		}
		for _, key := range m.Required {
			if m.Decision == Blocked {
				break
			}
			if slices.Contains(target.Unsupported, key) {
				m.Decision = Blocked
				break
			}
			if slices.Contains(target.Missing, key) {
				m.Decision = Unverified
			}
		}
		o.Mappings = append(o.Mappings, m)
	}
	if tooWide {
		return false, nil
	}
	return o.approveTypes(target, approved)
}

func (o *Entry) approveTypes(target Target, approved []string) (bool, error) {
	if !slices.ContainsFunc(o.Mappings, func(m Mapping) bool { return m.Decision == OverrideRequired }) {
		return false, nil
	}
	hash, err := artifact.Hash(struct {
		Table, Structure, TargetName, Profile string
		Mappings                              []Mapping
	}{o.StableID, o.Fingerprint, o.TargetName, target.ProfileID, o.Mappings})
	if err != nil {
		return false, err
	}
	o.TypeApprovalHash = hash
	if _, ok := slices.BinarySearch(approved, hash); !ok {
		return true, nil
	}
	for i := range o.Mappings {
		if o.Mappings[i].Decision == OverrideRequired {
			o.Mappings[i].Decision = Auto
		}
	}
	return false, nil
}
