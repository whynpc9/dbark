package plan

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target/dm8"
)

// This route uses prepared inserts and reconciles DDL through the catalog.
// No native array, transactional DDL or identity capability is assumed.
func dm8Target(namespace string, r profile.Report) Target {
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
	if e.Adapter != "dm8" || e.Role != "target" || e.Driver != dm8.Driver || e.CGO != "0" ||
		e.OS == "" || e.Arch == "" || e.Toolchain == "" || e.ProductVersion == "" || e.ProductVersion == "unverified" ||
		e.Mode != "NORMAL, COMPATIBLE_MODE=0" || e.Settings["encoding"] != "UTF-8" ||
		e.Settings["case_sensitive"] != "1" || e.Settings["page_bytes"] != "16384" {
		t.Missing = append(t.Missing, "target_environment")
	}
	for _, name := range t.Required {
		c := r.Profile.Capabilities[name]
		switch {
		case c.State == profile.Unsupported && c.Provenance == "tested" && r.Evidence.Observations[name] != "":
			t.Unsupported = append(t.Unsupported, name)
		case !r.Tested(name),
			name == "max_bind_parameters" && c.VerifiedCount <= 0,
			(name == "max_statement_bytes" || name == "max_verified_value_bytes" || name == "max_verified_row_bytes") && c.VerifiedBytes <= 0:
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

// columnType renders only closed, typed catalog fields. SQL Server lengths
// are bytes, including two bytes per UTF-16 code unit. Fixed strings require
// a separate preflight before loading to prevent additional target padding.
func columnType(c catalog.Column) (typ string, integer bool) {
	switch c.Type {
	case "tinyint":
		return "SMALLINT CHECK (" + quote(c.Name) + " BETWEEN 0 AND 255)", true
	case "smallint", "int", "bigint":
		return strings.ToUpper(c.Type), true
	case "numeric", "decimal":
		if c.Precision >= 1 && c.Precision <= 38 && c.Scale >= 0 && c.Scale <= c.Precision {
			return fmt.Sprintf("DECIMAL(%d,%d)", c.Precision, c.Scale), false
		}
	case "char", "nchar", "varchar", "nvarchar":
		n := c.MaxBytes
		if n <= 0 || n > 8000 {
			break
		}
		if strings.HasPrefix(c.Type, "n") {
			if n%2 != 0 {
				break
			}
			n /= 2
		}
		return fmt.Sprintf("%s(%d CHAR)", strings.ToUpper(strings.TrimPrefix(c.Type, "n")), n), false
	}
	return "", false
}

func tableDDL(namespace string, o catalog.Object) (string, []string) {
	if o.Kind != "table" {
		return "", []string{"unsupported_object"}
	}
	reasons := slices.Clone(o.Features)
	if !identifier(namespace) || !identifier(o.Name) || reserved(o.Name) {
		reasons = append(reasons, "target_identifier")
	}
	var columns []string
	validKey := false
	for _, c := range o.Columns {
		typ, integer := columnType(c)
		if !identifier(c.Name) {
			reasons = append(reasons, fmt.Sprintf("column_%d_identifier", c.Ordinal))
		}
		if typ == "" {
			reasons = append(reasons, fmt.Sprintf("column_%d_type", c.Ordinal))
		}
		if len(c.Features) > 0 {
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
	if !validKey {
		reasons = append(reasons, "single_integer_primary_key_required")
	}
	if len(reasons) > 0 {
		return "", reasons
	}
	columns = append(columns, "    PRIMARY KEY ("+quote(o.PrimaryKey[0])+")")
	return "CREATE TABLE " + quote(namespace) + "." + quote(o.Name) + " (\n" + strings.Join(columns, ",\n") + "\n);\n", nil
}
