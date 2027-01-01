package plan

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/value"
)

func (c Contract) crossPolicy() bool {
	return c.Verification.Level == "full" && c.Policy.Consistency == "frozen_writes" && len(c.Policy.Transformations) == 0
}

// Physical declarations are derived from source metadata. Neither target
// interpolates a type string supplied in an approval or migration package.
// The source columns remain untouched for decoding, digests and evidence.
func (e Entry) projectionRules() string {
	if e.Layout != nil {
		return e.Layout.Rules
	}
	if e.Conversion != nil {
		return e.Conversion.Rules
	}
	return ""
}

func (e Entry) targetDeclarations(o catalog.Object) catalog.Object {
	switch e.projectionRules() {
	case SQLServerKingbaseRules:
		for i, c := range o.Columns {
			o.Columns[i] = toKingbase(c)
		}
	case PostgresDM8Rules:
		for i, c := range o.Columns {
			o.Columns[i] = toDM8(c)
		}
		// Each approved member of a flattened hierarchy is an ordinary
		// table. Unknown features still reach the DDL gate.
		o.Features = slices.DeleteFunc(slices.Clone(o.Features), func(f string) bool {
			return f == "partition" || f == "partition_root" || f == "inheritance"
		})
	}
	return o
}

// The shared stored-column renderer uses the catalog feature names from
// PostgreSQL. Keep SQL Server's type and value contract independent.
func storedFeatures(c catalog.Column) catalog.Column {
	c.Features = slices.Clone(c.Features)
	for i, f := range c.Features {
		switch f {
		case "computed":
			c.Features[i] = "generated"
			c.Features = append(c.Features, "default")
		case "default_or_rule":
			c.Features[i] = "default"
		}
	}
	return c
}

func toKingbase(c catalog.Column) catalog.Column {
	c.Postgres = &catalog.PostgresType{Family: "builtin", Modifier: -1}
	c = storedFeatures(c)
	switch c.Type {
	case "tinyint":
		c.Type, c.MaxBytes = "smallint", 2
	case "bit":
		c.Type = "boolean"
	case "decimal", "money", "smallmoney":
		c.Type = "numeric"
	case "char", "varchar", "nchar", "nvarchar":
		n := c.MaxBytes
		if strings.HasPrefix(c.Type, "n") {
			n /= 2
		}
		c.Type, c.MaxBytes = "character varying", n*4
		c.Postgres.Modifier = n + 4
	case "binary", "varbinary":
		c.Type = "bytea"
	case "timestamp", "rowversion":
		c.Type, c.MaxBytes = "bytea", 8
	case "uniqueidentifier":
		c.Type = "uuid"
	case "datetime", "smalldatetime", "datetime2", "time":
		if c.Type != "time" {
			c.Type = "timestamp"
		}
		c.Scale = min(c.Scale, 6)
		c.Postgres.Modifier = c.Scale
	}
	return c
}

func sqlKingbaseMapping(c catalog.Column) Mapping {
	m := Mapping{Column: c.Ordinal, Source: c.Type, Rules: SQLServerKingbaseRules, Encoding: value.Version,
		LossPolicy: "exact_only", Read: "native", Bind: "native", Preflight: "integer_range", Decision: Blocked}
	t, err := value.Describe(c)
	if err != nil || c.Postgres != nil {
		return m
	}
	m.Canonical = t
	dst := toKingbase(c)
	switch c.Type {
	case "smallint", "int", "bigint":
		m.Target = strings.ToUpper(c.Type)
	case "tinyint":
		m.Target = "SMALLINT"
		m.Behavior = []string{"unsigned_byte_to_signed_smallint"}
	case "bit":
		m.Target, m.Preflight = "BOOLEAN", "boolean"
	case "numeric", "decimal", "money", "smallmoney":
		m.Target, m.Read, m.Bind, m.Preflight = pgDeclaration(dst), "decimal_text", "parameter_numeric_cast", "precision_scale_range"
		if t.Kind != "decimal" {
			m.Read = "money_text_style_2"
			m.Behavior = []string{"wider_decimal_range"}
		}
	case "char", "nchar", "varchar", "nvarchar":
		if c.MaxBytes > 8000 {
			return m
		}
		m.Target = fmt.Sprintf("VARCHAR(%d)", t.Width)
		m.Read, m.Bind, m.Preflight = "strict_utf16", "utf8", "unicode_no_nul_preserve_padding"
		m.Behavior = []string{t.Unit + "_to_characters", "no_embedded_nul"}
		m.Narrowing = true
		if t.Kind == "fixed_text" {
			m.Behavior = append(m.Behavior, "fixed_to_variable_preserve_existing_padding")
		}
	case "uniqueidentifier":
		m.Target, m.Read, m.Bind, m.Preflight = "UUID", "uuid_text", "parameter_hex", "network_uuid"
		m.Behavior = []string{"native_uuid_order"}
	case "varbinary", "binary", "timestamp", "rowversion":
		if c.MaxBytes > 8000 {
			return m
		}
		m.Target, m.Bind, m.Preflight = "BYTEA", "parameter_hex", "exact_history_bytes"
		m.Behavior = []string{"binary_width_to_bytea"}
		if t.Kind == "rowversion" {
			m.Behavior = []string{"historical_rowversion_only"}
		}
	case "date":
		m.Target, m.Bind, m.Preflight = "DATE", "iso_date", "calendar_date"
	case "datetime", "smalldatetime", "datetime2", "time":
		m.Target, m.Bind, m.Preflight = pgDeclaration(dst), "parameter_temporal_cast", "exact_microseconds"
		if c.Scale > 6 {
			m.Behavior = []string{"microsecond_precision"}
			m.Narrowing = true
		}
		if c.Type == "datetime" || c.Type == "smalldatetime" {
			m.Behavior = []string{"legacy_rounding_not_reproduced"}
		}
	default:
		// In particular TIMESTAMPTZ would discard the original offset of
		// a DATETIMEOFFSET. A UTC instant is insufficient for that type.
		return m
	}
	m.Decision = Auto
	if len(m.Behavior) > 0 {
		m.Decision = OverrideRequired
	}
	return m
}

// Stay within the measured inline path. Longer source declarations need a
// reported narrowing and an exact, whole-row preflight before target DDL.
const (
	DMTextCharacters = 2000
	DMBinaryBytes    = 7800
)

func toDM8(c catalog.Column) catalog.Column {
	if _, err := value.Describe(c); c.Postgres == nil || err != nil {
		c.Type = ""
		return c
	}
	c.Postgres = nil
	c.Features = slices.Clone(c.Features)
	if i := slices.Index(c.Features, "default"); c.Generated != nil && i >= 0 {
		c.Features = slices.Delete(c.Features, i, i+1)
	}
	for i, f := range c.Features {
		switch f {
		case "generated":
			c.Features[i] = "computed"
		case "default":
			c.Features[i] = "default_or_rule"
		}
	}
	switch c.Type {
	case "smallint", "int", "bigint":
	case "boolean":
		c.Type = "bit"
	case "numeric":
		c.Precision, c.Scale = KingbaseNumeric(c)
		if c.Precision == 0 || c.Precision > 38 {
			c.Type = ""
		}
	case "character varying", "text":
		n := c.MaxBytes / 4
		if c.Type == "text" || c.MaxBytes == -1 {
			n = DMTextCharacters
		}
		c.Type, c.MaxBytes = "varchar", n
		if n > 8000 {
			c.Type = ""
		}
	case "bytea":
		c.Type, c.MaxBytes = "varbinary", DMBinaryBytes
	case "uuid":
		c.Type, c.MaxBytes = "uniqueidentifier", 16
	case "time":
	case "timestamp":
		c.Type = "datetime2"
	case "timestamptz":
		c.Type = "datetimeoffset"
	default:
		c.Type = ""
	}
	return c
}

func postgresDMMapping(c catalog.Column) Mapping {
	dst := toDM8(c)
	m := mapping(dst)
	m.Source, m.Rules, m.Encoding = c.Type, PostgresDM8Rules, value.PostgresVersion
	t, err := value.Describe(c)
	if err != nil || dst.Type == "" || m.Decision == Blocked {
		m.Decision = Blocked
		return m
	}
	m.Canonical = t
	m.Behavior = nil
	m.Narrowing = false
	switch c.Type {
	case "numeric":
		m.Read, m.Preflight = "decimal_text", "finite_exact_decimal"
		m.Behavior = []string{"numeric_nan_not_supported"}
		m.Narrowing = true
	case "character varying", "text":
		m.Read, m.Preflight = "utf8", "utf8_character_length"
		if c.Type == "text" || c.MaxBytes == -1 {
			m.Behavior = []string{"unbounded_text_to_varchar_2000"}
			m.Narrowing = true
		}
	case "bytea":
		m.Read, m.Preflight = "network_hex", "inline_binary_length"
		m.Behavior = []string{"unbounded_bytea_to_varbinary_7800"}
		m.Narrowing = true
	case "uuid":
		m.Read = "network_hex"
		m.Behavior = []string{"binary_uuid_order"}
	case "timestamp", "timestamptz", "time":
		m.Read, m.Preflight = "iso_utc_text", "finite_dm_calendar_and_clock"
		m.Narrowing = true
		m.Behavior = []string{"finite_calendar_years_1_to_9999_except_1582_gap"}
		if c.Type == "time" {
			m.Behavior = []string{"clock_before_24_hours"}
		}
		if c.Type == "timestamptz" {
			m.Behavior = append(m.Behavior, "utc_instant_fixed_offset_zero")
		}
	}
	m.Decision = Auto
	if len(m.Behavior) > 0 {
		m.Decision = OverrideRequired
	}
	return m
}

// InlineSlot uses the target declaration even for a SQL NULL.
func InlineSlot(c catalog.Column, rules string) int64 {
	if rules == PostgresDM8Rules {
		c = toDM8(c)
	}
	return FixedInline(c)
}

// Each dialect supplies its declarations and refusal reasons. Apply the
// same approval, sizing and coverage checks to the resulting objects.
type renderObject func(Entry, string) (string, []Mapping, []string)

func (p Plan) finishTyped(entries []Entry, r profile.Report, object renderObject) (Plan, error) {
	usedApprovals := 0
	for _, e := range entries {
		if e.Decision == Excluded {
			p.Objects = append(p.Objects, e)
			continue
		}
		ddl, maps, reasons := object(e, p.Rules)
		e.Mappings = maps
		pending, err := e.approveTypes(p.Target, p.Policy.TypeApprovals)
		if err != nil {
			return Plan{}, err
		}
		if e.TypeApprovalHash != "" && !pending {
			usedApprovals++
		}
		e.BehaviorChanged = e.TypeApprovalHash != "" || len(e.Changes) > 0
		e.Reasons = append(e.Reasons, reasons...)
		caps := r.Profile.Capabilities
		if ddl != "" && e.Kind == "table" {
			binds, insert := e.writeShape()
			if IsOceanBase(p.Rules) {
				ddl, _ = OceanBaseTableDDL(ddl, "")
			}
			if n := caps["max_bind_parameters"].VerifiedCount; n > 0 && binds > n {
				e.refuse("bind_limit")
			}
			if n := caps["max_statement_bytes"].VerifiedBytes; n > 0 && max(int64(len(ddl)), insert) > n {
				e.refuse("statement_limit")
			}
		}
		if n := caps["max_statement_bytes"].VerifiedBytes; n > 0 && (KingbaseStructure(p.Rules) || IsOceanBase(p.Rules)) {
			if int64(len(ddl)) > n || int64(len(e.SequenceOwnership())) > n || e.Conversion != nil && e.Conversion.StatementBytes > n {
				e.refuse("statement_limit")
			}
			steps, err := e.StructureSteps()
			if err != nil || slices.ContainsFunc(steps, func(s StructureStep) bool { return int64(len(s.SQL)) > n }) {
				e.refuse("statement_limit")
			}
		}
		if len(p.Target.Unsupported) > 0 {
			e.refuse("unsupported_capability")
		}
		switch {
		case e.Exclusion != nil:
			e.Decision = OverrideRequired
			e.refuse("exclusion_approval_required")
		case len(e.Reasons) > 0:
			e.Decision = Blocked
		case e.structurePending() || pending:
			e.Decision = OverrideRequired
			if e.structurePending() {
				e.refuse("structure_approval_required")
			}
			if pending {
				e.refuse("type_behavior_approval_required")
			}
		case len(p.Blockers) > 0:
			e.Decision = OverrideRequired
			e.Reasons = slices.Clone(p.Blockers)
		case !p.InventoryComplete || len(p.Target.Missing) > 0:
			e.Decision = Unverified
			if !p.InventoryComplete {
				e.refuse("incomplete_inventory")
			}
			if len(p.Target.Missing) > 0 {
				e.refuse("target_evidence_required")
			}
		default:
			p.Scope.Coverage.Approved = append(p.Scope.Coverage.Approved, e.StableID)
		}
		if e.Decision != Auto {
			p.Executable = false
		}
		p.Objects = append(p.Objects, e)
	}
	if usedApprovals != len(p.Policy.TypeApprovals) {
		p.Executable = false
		p.Blockers = append(p.Blockers, "unmatched_type_approval")
	}
	slices.Sort(p.Scope.Coverage.Approved)
	return p.finish()
}

func (p Plan) validTypedObjects(object renderObject) bool {
	for _, e := range p.Objects {
		if e.Decision == Excluded {
			continue
		}
		_, mappings, reasons := object(e, p.Rules)
		want := e
		want.Mappings, want.TypeApprovalHash = mappings, ""
		pending, err := want.approveTypes(p.Target, p.Policy.TypeApprovals)
		if err != nil || !reflect.DeepEqual(e.Mappings, want.Mappings) || e.BehaviorChanged != (len(e.Changes) > 0 || want.TypeApprovalHash != "") ||
			e.TypeApprovalHash != want.TypeApprovalHash || (p.Executable && (pending || len(reasons) > 0)) {
			return false
		}
	}
	return true
}
