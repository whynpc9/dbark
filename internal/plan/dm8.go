package plan

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// This route uses prepared inserts and reconciles DDL through the catalog.
// No native array, transactional DDL or identity capability is assumed.
func dm8Target(namespace string, r profile.Report, objects []catalog.Object, version int, rules string) Target {
	e := r.Profile.Environment
	t := Target{Kind: "dm8", Namespace: namespace, ProfileID: r.Profile.ID, EnvironmentFingerprint: r.Profile.EnvironmentFingerprint,
		Required: []string{
			"authentication", "cgo_disabled", "tls_verify", "strong_read_route", "session_reconnect", "driver_reconnect",
			"cancel_semantics", "query_timeout", "namespace_guard", "controller_mutex", "physical_identity", "ddl_reconciliation",
			"transactional_insert_with_ledger", "auto_commit", "claim_wait_commit", "claim_wait_rollback", "commit_reconciliation",
			"deadlock_rollback", "reliable_chunk_recovery", "write_strategy", "max_rows_unlimited", "max_bind_parameters", "max_statement_bytes",
			"max_verified_value_bytes", "max_verified_row_bytes", "golden_write", "null", "empty_string", "unicode", "exact_decimal",
		},
	}
	if e.Adapter != "dm8" || e.Role != "target" || e.Driver != profile.DM8Driver || e.CGO != "0" ||
		e.OS == "" || e.Arch == "" || e.Toolchain == "" || e.ProductVersion == "" || e.ProductVersion == "unverified" ||
		e.Mode != "NORMAL, COMPATIBLE_MODE=0" || e.Settings["encoding"] != "UTF-8" ||
		e.Settings["case_sensitive"] != "1" || e.Settings["page_bytes"] != "16384" {
		t.Missing = append(t.Missing, "target_environment")
	}
	if version >= BudgetVersion {
		// The pinned reader and binder only handle whole values. Neither
		// a streaming claim on one end nor a spool proves safe LOB reads.
		t.Required = append(t.Required, "lob_read_mode", "lob_write_mode")
	}
	if rules == TransformRules {
		t.Required = append(t.Required, "checked_projection")
	}
	if version >= ScopeVersion {
		t.Required = append(t.Required, "max_identifier_bytes")
	}
	if version >= CoreVersion {
		t.Required = append(t.Required, "max_inline_row_bytes")
		if r.Tested("max_inline_row_bytes") {
			t.InlineBytes = r.Profile.Capabilities["max_inline_row_bytes"].VerifiedBytes
		}
		for _, o := range objects {
			if version >= ViewVersion && o.Kind == "view" {
				t.Required = append(t.Required, sqlsyntax.Grammar)
			}
			if version >= GeneratorVersion && o.Generator != nil {
				capability := "identity_explicit_insert"
				if o.Kind == "sequence" {
					capability = "sequence_reseed"
				}
				t.Required = append(t.Required, capability)
			}
			if version >= StructureVersion && (o.Rule != nil || slices.ContainsFunc(o.Columns, func(c catalog.Column) bool { return c.Generated != nil })) {
				t.Required = append(t.Required, "integer_structure")
			}
			for _, col := range o.Columns {
				m := mapping(col)
				if rules == PostgresDM8Rules {
					m = postgresDMMapping(col)
				}
				t.Required = append(t.Required, m.Required...)
			}
		}
		slices.Sort(t.Required)
		t.Required = slices.Compact(t.Required)
		if slices.Contains(t.Required, "max_decimal_precision") && r.Tested("max_decimal_precision") {
			t.DecimalPrecision = r.Profile.Capabilities["max_decimal_precision"].VerifiedCount
		}
		if slices.Contains(t.Required, "core_types_v2") && (e.Settings["ifun_datetime_mode"] != "0" || e.Settings["time_mode"] != "1") {
			t.Missing = append(t.Missing, "temporal_settings")
		}
	}
	for _, name := range t.Required {
		c := r.Profile.Capabilities[name]
		switch {
		case c.State == profile.Unsupported && c.Provenance == "tested" && r.Evidence.Observations[name] != "":
			t.Unsupported = append(t.Unsupported, name)
		case !r.Tested(name),
			name == "max_identifier_bytes" && c.VerifiedBytes != identifierBytes,
			(name == "max_bind_parameters" || name == "max_decimal_precision") && c.VerifiedCount <= 0,
			(name == "max_statement_bytes" || name == "max_verified_value_bytes" || name == "max_verified_row_bytes" || name == "max_inline_row_bytes") && c.VerifiedBytes <= 0:
			t.Missing = append(t.Missing, name)
		}
	}
	slices.Sort(t.Required)
	slices.Sort(t.Missing)
	slices.Sort(t.Unsupported)
	return t
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func identifier(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 128 && !strings.ContainsFunc(s, unicode.IsControl)
}

func reserved(name string) bool {
	switch strings.ToLower(name) {
	case "migration_jobs", "table_generations", "chunk_receipts", "table_receipts", "ddl_steps":
		return true
	}
	return false
}

func tableDDL(namespace string, o catalog.Object, layout *Layout, counter *Counter, seed *int64, version int, direct, spool bool) (string, []string) {
	if o.Kind != "table" {
		return "", []string{"unsupported_object"}
	}
	members, reasons := layout.table(o.Features)
	if !identifier(namespace) || !identifier(o.Name) || reserved(o.Name) {
		reasons = append(reasons, "target_identifier")
	}
	var columns []string
	validKey := false
	for _, c := range o.Columns {
		typ := mapping(c).Target
		if version == 1 && !basicType(c.Type) {
			typ = ""
		}
		integer := c.Type == "int" || c.Type == "smallint" || c.Type == "bigint" || c.Type == "tinyint"
		if !identifier(c.Name) {
			reasons = append(reasons, fmt.Sprintf("column_%d_identifier", c.Ordinal))
		}
		if typ == "" {
			reasons = append(reasons, fmt.Sprintf("column_%d_type", c.Ordinal))
			if version >= BudgetVersion && unbounded(c) {
				reasons = append(reasons, fmt.Sprintf("column_%d_lob_whole_value_unbounded", c.Ordinal))
			}
		}
		var supported bool
		identity := counter != nil && counter.Column == c.Ordinal
		if identity {
			n := ":dbark_capture_seed"
			if seed != nil {
				n = fmt.Sprint(*seed)
			}
			typ += " IDENTITY(" + n + ",1)"
		}
		typ, supported = layout.column(c, typ, identity)
		if !supported {
			reasons = append(reasons, fmt.Sprintf("column_%d_features", c.Ordinal))
		}
		if len(o.PrimaryKey) == 1 && o.PrimaryKey[0] == c.Name && integer && !c.Nullable {
			validKey = true
		}
		if !c.Nullable {
			typ += " NOT NULL"
		}
		columns = append(columns, "    "+quote(c.Name)+" "+typ)
	}
	if direct {
		if version < DirectVersion || spool || len(o.PrimaryKey) != 0 || o.PrimaryIndex != nil {
			reasons = append(reasons, "invalid_whole_table_strategy")
		}
		// Named members are installed after publication. A retired
		// generation must not occupy any of their approved names.
		members = nil
	} else if spool {
		if version < PackageVersion || len(o.PrimaryKey) != 0 || o.PrimaryIndex != nil {
			reasons = append(reasons, "invalid_table_spool")
		}
	} else if version >= DirectVersion && len(o.PrimaryKey) == 0 {
		reasons = append(reasons, "table_spool_required")
	} else if !validKey {
		reasons = append(reasons, "single_integer_primary_key_required")
	}
	if len(reasons) > 0 {
		return "", reasons
	}
	if validKey {
		columns = append(columns, "    PRIMARY KEY ("+quote(o.PrimaryKey[0])+")")
	}
	columns = append(columns, members...)
	return "CREATE TABLE " + quote(namespace) + "." + quote(o.Name) + " (\n" + strings.Join(columns, ",\n") + "\n);\n", nil
}

// InsertSQL is the single-row statement the writer actually prepares.
// Admission must count the same casts, escaped identifiers and placeholders.
func (o Entry) InsertSQL() string {
	q, _ := o.preparedInsert()
	return q
}

func (o Entry) preparedInsert() (string, int) {
	var fields, params []string
	for _, c := range o.Physical().Columns {
		if !o.Writable(c.Ordinal) {
			continue
		}
		fields = append(fields, quote(c.Name))
		if IsOceanBase(o.projectionRules()) {
			params = append(params, "?")
			continue
		}
		if len(o.Mappings) > 0 && IsKingbase(o.Mappings[0].Rules) {
			bind := fmt.Sprintf("$%d", len(fields))
			if IsKingbaseTyped(o.Mappings[0].Rules) {
				bind = postgresBind(c, bind)
			} else if c.Type == "numeric" {
				bind += fmt.Sprintf("::numeric(%d,%d)", c.Precision, c.Scale)
			}
			params = append(params, bind)
			continue
		}
		bind := "?"
		switch c.Type {
		case "decimal", "numeric", "money", "smallmoney":
			bind = fmt.Sprintf("CAST(? AS DECIMAL(%d,%d))", c.Precision, c.Scale)
		case "date":
			bind = "CAST(? AS DATE)"
		case "time":
			bind = fmt.Sprintf("CAST(? AS TIME(%d))", min(c.Scale, 6))
		case "datetime", "smalldatetime", "datetime2":
			bind = "TO_TIMESTAMP(?,'YYYY-MM-DD HH24:MI:SS.FF7')"
		case "datetimeoffset":
			bind = "TO_TIMESTAMP_TZ(?,'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM')"
		}
		params = append(params, bind)
	}
	return "INSERT INTO " + o.TargetName + " (" + strings.Join(fields, ",") + ") VALUES (" + strings.Join(params, ",") + ")", len(params)
}

func (o Entry) writeShape() (binds, bytes int64) {
	q, n := o.preparedInsert()
	size := len(q)
	if o.Direct != nil {
		// The writer binds to the private DBK_G_<32 hex> stage.
		size += len(quote("DBK_G_")) + 32 - len(quote(o.PhysicalName()))
	}
	return int64(n), int64(size)
}

// BatchRows caps even a group of repeated single-row executions by the
// tested parameter and SQL budgets. A zero result forbids the write.
func (o Entry) BatchRows(rows int, r profile.Report) int {
	binds, size := o.writeShape()
	if rows <= 0 || binds <= 0 || size <= 0 || !r.Tested("max_bind_parameters") || !r.Tested("max_statement_bytes") {
		return 0
	}
	caps := r.Profile.Capabilities
	return int(max(0, min(int64(rows), caps["max_bind_parameters"].VerifiedCount/binds, caps["max_statement_bytes"].VerifiedBytes/size)))
}

// SQL Server reports pointer sizes for legacy text and image columns.
// MAX, XML and these pointers do not bound what the driver allocates.
func unbounded(c catalog.Column) bool {
	switch c.Type {
	case "image", "text", "ntext", "xml":
		return true
	case "varchar", "nvarchar", "varbinary":
		return c.MaxBytes <= 0
	}
	return false
}
