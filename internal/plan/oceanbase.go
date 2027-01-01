package plan

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/structure"
)

const oceanNames = "oceanbase_mysql_utf8mb4_lowercase_64_nfkc_fold_v1"

// OceanBaseTableDDL and OceanBaseViewDDL also size the real statements
// during planning. The run identity affects the token but never its length.
func OceanBaseTableDDL(ddl, identity string) (stmt, token string) {
	token = oceanMarker(identity, ddl)
	return strings.TrimSuffix(strings.TrimSpace(ddl), ";") + " COMMENT = '" + token + "'", token
}

// OceanBase retains the derived-table alias in SHOW CREATE VIEW, so an
// interrupted CREATE can be attributed before its object ID was recorded.
func (o Entry) OceanBaseViewDDL(query, identity string) (stmt, token string) {
	token = oceanMarker(identity, o.StableID+query)
	return "CREATE VIEW " + o.TargetName + " " + o.ViewColumns() + " AS SELECT " + quote(token) + ".* FROM (" + query + ") " + quote(token), token
}

func oceanMarker(identity, ddl string) string {
	return "dbk_" + artifact.SHA256([]byte(identity + ":" + ddl))[:40]
}

var oceanAccount = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func OceanBaseNamespace(s string) bool {
	return oceanAccount.MatchString(s) && !slices.Contains([]string{"sys", "root", "mysql", "oceanbase", "information_schema", "performance_schema", "test", "dbark_probe"}, s)
}

func (o *Entry) oceanNames(namespace, prefix string) {
	name := prefix + o.Name
	n := &NameMap{}
	n.Name, n.Shortened = shortenTo(strings.ToLower(name), profile.OceanBaseIdentifiers)
	o.Names = n
	o.TargetName = quote(namespace) + "." + quote(n.Name)
	// The stored-expression parser needs backtick identifiers even in
	// ANSI_QUOTES mode. Keep both quoting forms unambiguous.
	valid := func(s string) bool {
		return s != "" && validSpelling(s) && !strings.ContainsAny(s, "\"`") && !strings.ContainsFunc(s, func(r rune) bool { return r > 0xffff })
	}
	if !OceanBaseNamespace(namespace) || !valid(name) || strings.ContainsAny(name, "./\\") || reserved(fold(n.Name)) || strings.HasPrefix(fold(n.Name), "dbk_") {
		o.refuse("target_identifier")
	}
	before, after := map[string]bool{}, map[string]bool{}
	for _, c := range o.Columns {
		to, short := shortenTo(c.Name, profile.OceanBaseIdentifiers)
		n.Columns = append(n.Columns, ColumnName{c.Ordinal, to, short})
		if !valid(c.Name) || strings.HasPrefix(fold(to), "__ob_") {
			o.refuse(fmt.Sprintf("column_%d_identifier", c.Ordinal))
		}
		a, b := fold(c.Name), fold(to)
		if before[a] || after[b] {
			o.refuse("column_name_collision")
		}
		before[a], after[b] = true, true
	}
}

func oceanTarget(namespace string, r profile.Report) Target {
	e := r.Profile.Environment
	t := Target{Kind: "oceanbase_mysql", Namespace: namespace, ProfileID: r.Profile.ID, EnvironmentFingerprint: r.Profile.EnvironmentFingerprint,
		Required: []string{
			"authentication", "cgo_disabled", "tls_verify", "session_identity", "strong_read_route", "session_reconnect", "driver_reconnect",
			"cancel_semantics", "query_timeout", "namespace_guard", "controller_mutex", "physical_identity", "ddl_reconciliation", "transactional_ddl",
			"transactional_insert_with_ledger", "auto_commit", "claim_wait_commit", "claim_wait_rollback", "commit_reconciliation", "deadlock_rollback",
			"reliable_chunk_recovery", "warning_rejection", "write_strategy", "max_rows_unlimited", "max_bind_parameters", "max_statement_bytes",
			"max_verified_value_bytes", "max_verified_row_bytes", "max_identifier_bytes", "max_decimal_precision", "max_decimal_scale", "max_index_bytes",
			"golden_write", "null", "empty_string", "unicode", "exact_decimal", "binary", "uuid", "local_timestamp", "direct_empty_binary", "oceanbase_mysql_v1",
		}}
	s := e.Settings
	if t.ProfileID == "" || t.EnvironmentFingerprint == "" || e.Adapter != t.Kind || e.Role != "target" || e.Driver != profile.OceanBaseDriver || e.CGO != "0" ||
		e.OS == "" || e.Arch == "" || e.Toolchain == "" || e.ProductVersion != "5.7.25-OceanBase_CE-v4.3.5.6" || e.Mode != "MYSQL" ||
		s["tenant_id"] == "" || len(s["tenant_name_sha256"]) != 64 || s["tenant_role"] != "PRIMARY" || s["tenant_status"] != "NORMAL" || s["tenant_type"] != "USER" ||
		s["ob_read_consistency"] != "STRONG" || s["session_timezone"] != "+00:00" || s["encoding"] != "utf8mb4" || s["collation"] != "utf8mb4_bin" ||
		s["isolation"] != "READ-COMMITTED" || s["sql_mode"] != profile.OceanBaseMode || s["lower_case_table_names"] != "1" ||
		s["ob_query_timeout_us"] != "86400000000" || s["ob_trx_timeout_us"] != "86400000000" || s["ob_trx_lock_timeout_us"] != "2200000" ||
		s["load_data"] != "disabled" || s["external_loader"] != "disabled" || s["max_allowed_packet"] != "16777216" ||
		s["write_strategy"] != "prepared_row" && s["write_strategy"] != "prepared_multirow" {
		t.Missing = append(t.Missing, "target_environment")
	}
	slices.Sort(t.Required)
	for _, k := range t.Required {
		c := r.Profile.Capabilities[k]
		switch {
		case k == "transactional_ddl":
			// This dialect expects an observed implicit commit. An absent
			// observation is not interchangeable with a negative result.
			if c.State != profile.Unsupported || c.Provenance != "tested" || r.Evidence.Observations[k] == "" {
				t.Missing = append(t.Missing, k)
			}
		case c.State == profile.Unsupported && c.Provenance == "tested" && r.Evidence.Observations[k] != "":
			t.Unsupported = append(t.Unsupported, k)
		case !r.Tested(k), k == "max_identifier_bytes" && c.VerifiedBytes != profile.OceanBaseIdentifiers,
			k == "max_index_bytes" && c.VerifiedBytes != profile.OceanBaseIndexBytes,
			k == "max_decimal_precision" && c.VerifiedCount != profile.OceanBasePrecision,
			k == "max_decimal_scale" && c.VerifiedCount != profile.OceanBaseScale,
			k == "max_bind_parameters" && c.VerifiedCount <= 0,
			(k == "max_statement_bytes" || k == "max_verified_row_bytes" || k == "max_verified_value_bytes") && c.VerifiedBytes <= 0:
			t.Missing = append(t.Missing, k)
		case k == "max_decimal_precision":
			t.DecimalPrecision = c.VerifiedCount
		case k == "max_verified_row_bytes":
			t.InlineBytes = c.VerifiedBytes
		}
	}
	slices.Sort(t.Missing)
	return t
}

func OceanBaseVerified(r profile.Report) bool {
	t := oceanTarget("", r)
	return len(t.Missing) == 0 && len(t.Unsupported) == 0
}

func (p Plan) buildOceanBase(entries []Entry, r profile.Report) (Plan, error) {
	p.Target = oceanTarget(p.Target.Namespace, r)
	p.DAG = []string{"approve", "capture", "namespace_guard", "reconcile_implicit_ddl", "compile_views", "load", "validate_foreign_keys", "verify"}
	p.Preconditions = []string{"recheck_source_identity_and_schema", "freeze_source", "empty_target_namespace", "recheck_target_profile", "direct_primary_strong_reads", "transaction_slot_barrier", "preflight_transaction_bytes", "capture_all_column_domains"}
	if p.PostgresSource() {
		p.Preconditions = append(p.Preconditions, "postgresql_only_physical_relations", "postgresql_frame_max_1_mib")
	}
	if !p.crossPolicy() {
		p.Executable = false
		p.Blockers = append(p.Blockers, "unsupported_route_policy")
	}
	if !p.structures(entries) {
		p.Executable = false
		p.Blockers = append(p.Blockers, "unmatched_structure_approval")
	}
	if slices.ContainsFunc(entries, func(o Entry) bool { return o.Spool }) {
		p.Chunking.Strategy = "per_table"
	}
	var matched bool
	if p.ViewOrder, matched = p.planViews(entries); !matched {
		p.Executable = false
		p.Blockers = append(p.Blockers, "unmatched_view_override")
	}
	return p.finishTyped(entries, r, oceanObject)
}

func (p Plan) validOceanBase() bool {
	return (p.Chunking.Strategy == "integer_key_ranges" || p.Chunking.Strategy == "per_table") &&
		(!p.Executable || p.crossPolicy() && p.Target.DecimalPrecision == profile.OceanBasePrecision && slices.Contains(p.Target.Required, "oceanbase_mysql_v1")) &&
		p.validTypedObjects(oceanObject)
}

// Size even rejected text keys at four bytes per character. A prefix
// index could silently change uniqueness, so never shorten an index.
func oceanIndex(o, t *Entry, d structure.Rule, rules string) {
	width := 0
	for _, k := range d.Keys {
		if k.Descending {
			o.refuse("descending_index_unverified")
		}
		c, _, ok := column(t, k.Name)
		if !ok {
			continue
		}
		m := oceanMapping(c, rules)
		switch m.Canonical.Kind {
		case "int", "uint":
			width += m.Canonical.Width / 8
		case "text", "fixed_text":
			width += 4 * m.Canonical.Width
		case "varbinary", "binary":
			width += m.Canonical.Width
		}
	}
	if width > profile.OceanBaseIndexBytes {
		o.refuse("index_key_bytes")
	}
}
