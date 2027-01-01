package plan

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/value"
)

// The route has its own approval and encoding identities. No SQL Server or
// DM8 capability, approval or session setting is inherited.
const KingbaseRules = "postgresql_kingbasees_basic_v1"
const kingbaseNames = "kingbase_quoted_utf8_63_nfkc_fold_v1"

var kingbaseAccount = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

func KingbaseNamespace(s string) bool {
	return kingbaseAccount.MatchString(s) && !strings.HasPrefix(s, "pg_") && !slices.Contains([]string{"public", "information_schema", "system", "sys", "sysdba", "kingbase", "postgres"}, s)
}

func (o *Entry) kingbaseNames(namespace, prefix string) {
	name := prefix + o.Name
	o.Names = &NameMap{Name: name}
	o.TargetName = quote(namespace) + "." + quote(name)
	valid := func(s string) bool { return s != "" && validSpelling(s) && len(s) <= 63 }
	if !KingbaseNamespace(namespace) || !valid(name) || reserved(fold(name)) || strings.HasPrefix(fold(name), "dbk_pk_") {
		o.refuse("target_identifier")
	}
	seen := map[string]bool{}
	for _, c := range o.Columns {
		o.Names.Columns = append(o.Names.Columns, ColumnName{Ordinal: c.Ordinal, Name: c.Name})
		key := fold(c.Name)
		if !valid(c.Name) || slices.Contains([]string{"ctid", "xmin", "xmax", "tableoid", "cmin", "cmax"}, key) {
			o.refuse(fmt.Sprintf("column_%d_identifier", c.Ordinal))
		}
		if seen[key] {
			o.refuse("column_name_collision")
		}
		seen[key] = true
	}
}

func kingbaseTarget(namespace string, r profile.Report, rules string) Target {
	typed := IsKingbaseTyped(rules)
	e := r.Profile.Environment
	t := Target{Kind: "kingbasees", Namespace: namespace, ProfileID: r.Profile.ID, EnvironmentFingerprint: r.Profile.EnvironmentFingerprint,
		Required: []string{
			"authentication", "cgo_disabled", "tls_verify", "session_identity", "strong_read_route", "session_reconnect", "driver_reconnect",
			"cancel_semantics", "query_timeout", "namespace_guard", "controller_mutex", "physical_identity", "ddl_reconciliation", "transactional_ddl",
			"transactional_insert_with_ledger", "auto_commit", "claim_wait_commit", "claim_wait_rollback", "commit_reconciliation", "deadlock_rollback",
			"reliable_chunk_recovery", "warning_rejection", "write_strategy", "max_rows_unlimited", "max_bind_parameters", "max_statement_bytes",
			"max_verified_value_bytes", "max_verified_row_bytes", "max_identifier_bytes", "max_decimal_precision", "golden_write", "null", "empty_string", "unicode", "exact_decimal", "kingbase_basic_v1",
		}}
	s := e.Settings
	if KingbaseStructure(rules) {
		t.Required = append(t.Required, "kingbase_structure_v3")
	}
	if typed {
		t.Required = append(t.Required, "kingbase_types_v2")
		if s["date_style"] != "ISO, YMD" {
			t.Missing = append(t.Missing, "date_style")
		}
	}
	if t.ProfileID == "" || t.EnvironmentFingerprint == "" ||
		e.Adapter != "kingbasees" || e.Role != "target" || e.Driver != profile.KingbaseDriver || e.CGO != "0" ||
		e.OS == "" || e.Arch == "" || e.Toolchain == "" || e.ProductVersion != "KingbaseES V009R002C012" ||
		e.Mode != "pg" || s["encoding"] != "UTF8" || s["session_timezone"] != "UTC" || s["isolation"] != "read committed" ||
		s["tls"] != "verify-full" || s["ora_input_emptystr_isnull"] != "off" || (s["write_strategy"] != "prepared_row" && s["write_strategy"] != "prepared_multirow") {
		t.Missing = append(t.Missing, "target_environment")
	}
	slices.Sort(t.Required)
	for _, k := range t.Required {
		c := r.Profile.Capabilities[k]
		switch {
		case c.State == profile.Unsupported && c.Provenance == "tested" && r.Evidence.Observations[k] != "":
			t.Unsupported = append(t.Unsupported, k)
		case !r.Tested(k), k == "max_identifier_bytes" && c.VerifiedBytes != 63, k == "max_decimal_precision" && (c.VerifiedCount < 38 || typed && c.VerifiedCount < 1000),
			k == "max_bind_parameters" && c.VerifiedCount <= 0,
			(k == "max_statement_bytes" || k == "max_verified_row_bytes" || k == "max_verified_value_bytes") && c.VerifiedBytes <= 0:
			t.Missing = append(t.Missing, k)
		case k == "max_verified_row_bytes":
			t.InlineBytes = c.VerifiedBytes
		case k == "max_decimal_precision":
			t.DecimalPrecision = c.VerifiedCount
		}
	}
	slices.Sort(t.Missing)
	return t
}

func kingbaseMapping(c catalog.Column, rules string) Mapping {
	if rules == SQLServerKingbaseRules {
		return sqlKingbaseMapping(c)
	}
	m := Mapping{Column: c.Ordinal, Source: c.Type, Encoding: value.Version, Rules: rules, LossPolicy: "exact_only",
		Read: "native", Bind: "native", Preflight: "integer_range", Decision: Blocked}
	if IsKingbaseTyped(rules) {
		m.Encoding = value.PostgresVersion
	}
	if (c.Postgres != nil) != (IsKingbaseTyped(rules)) {
		return m
	}
	t, err := value.Describe(c)
	if err != nil || !KingbaseStructure(rules) && (len(c.Features) != 0 || c.Generated != nil) {
		return m
	}
	switch c.Type {
	case "smallint", "int", "bigint":
		if c.MaxBytes != t.Width/8 {
			return m
		}
		m.Read = "signed_int64"
		m.Target = strings.ToUpper(c.Type)
	case "boolean":
		m.Target, m.Preflight = "BOOLEAN", "boolean"
	case "character varying":
		if c.MaxBytes > 8000 && rules == KingbaseRules {
			return m
		}
		m.Target, m.Preflight = fmt.Sprintf("VARCHAR(%d)", t.Width), "utf8_character_length"
		if c.MaxBytes == -1 {
			m.Target, m.Preflight = "VARCHAR", "utf8_empty_distinct_from_null"
		}
	case "numeric", "time", "timestamp", "timestamptz", "text", "bytea", "uuid", "json", "jsonb":
		if IsKingbaseTyped(rules) {
			m = pgMapping(c, m)
			break
		}
		if c.Type != "numeric" {
			return m
		}
		m.Target = fmt.Sprintf("NUMERIC(%d,%d)", t.Width, t.Scale)
		m.Read, m.Bind, m.Preflight = "decimal_text", "parameter_numeric_cast", "finite_exact_decimal"
	default:
		return m
	}
	m.Canonical, m.Decision = t, Auto
	return m
}

func (o Entry) KingbasePK() string { return "dbk_pk_" + artifact.SHA256([]byte(o.StableID))[:32] }

// Only this closed set of typed declarations reaches SQL. Target type strings
// carried in JSON are checked against the declarations, never interpolated.
func kingbaseTable(o Entry, rules string) (string, []Mapping, []string) {
	if o.Kind != "table" {
		return "", nil, []string{"unsupported_object"}
	}
	supported := pgTableFeatures(o, rules) && o.DefinitionDigest != "" && len(o.Dependencies) == 0
	if rules == SQLServerKingbaseRules {
		// SQL Server reports computed-column references to their own table.
		// The expression and referenced columns are checked by the layout.
		supported = !slices.ContainsFunc(o.Dependencies, func(d catalog.Dependency) bool {
			return d.Kind != "expression" || d.ObjectID != o.StableID
		})
	}
	if o.Names == nil || len(o.Names.Columns) != len(o.Columns) || len(o.Columns) == 0 || !supported ||
		!KingbaseStructure(rules) && o.HasStructure() || o.HasGenerator() || o.View != nil {
		return "", nil, []string{"unsupported_table_feature"}
	}
	var fields, reasons []string
	var mappings []Mapping
	key := ""
	for i, c := range o.Physical().Columns {
		m := kingbaseMapping(o.Columns[i], rules)
		if KingbaseStructure(rules) && !o.Writable(c.Ordinal) {
			m.Bind = "generated_read_only"
		}
		mappings = append(mappings, m)
		if m.Decision == Blocked {
			reason := "unsupported"
			if d := c.Postgres; d != nil {
				if d.Family != "builtin" {
					reason += "_" + d.Family
				}
				if d.OIDCandidate {
					reason += "_large_object_reference_mapping_required"
				}
			}
			reasons = append(reasons, fmt.Sprintf("column_%d_%s", c.Ordinal, reason))
			continue
		}
		typ := m.Target
		if KingbaseStructure(rules) {
			var ok bool
			typ, ok = o.Layout.postgresColumn(c, typ)
			if !ok {
				reasons = append(reasons, fmt.Sprintf("column_%d_unsupported_declaration", c.Ordinal))
				continue
			}
		}
		def := quote(c.Name) + " " + typ
		if !c.Nullable {
			def += " NOT NULL"
		}
		if len(o.PrimaryKey) == 1 && c.Name == o.PrimaryKey[0] && !c.Nullable && m.Canonical.Kind == "int" {
			key = quote(c.Name)
		}
		fields = append(fields, def)
	}
	if KingbaseStructure(rules) {
		if o.Spool && len(o.PrimaryKey) > 1 {
			key = structure.ColumnSQL(o.Physical().PrimaryKey)
		}
		var features []string
		if rules == SQLServerKingbaseRules {
			features = o.Features
		}
		members, blocked := o.Layout.table(features)
		reasons = append(reasons, blocked...)
		fields = append(fields, members...)
		if !slices.ContainsFunc(o.Columns, func(c catalog.Column) bool { return o.Writable(c.Ordinal) }) {
			reasons = append(reasons, "no_writable_columns")
		}
	}
	if key == "" && (!o.Spool || len(o.PrimaryKey) != 0) {
		reasons = append(reasons, "integer_primary_key_required")
	}
	if len(reasons) != 0 {
		return "", mappings, reasons
	}
	if key != "" {
		fields = append(fields, "CONSTRAINT "+quote(o.KingbasePK())+" PRIMARY KEY ("+key+")")
	}
	return "CREATE TABLE " + o.TargetName + " (\n  " + strings.Join(fields, ",\n  ") + "\n);\n", mappings, nil
}

func (p Plan) kingbasePolicy() bool {
	if p.Rules == SQLServerKingbaseRules {
		return p.crossPolicy()
	}
	return p.Policy.Consistency == "frozen_writes" && p.Verification.Level == "full" && (KingbaseStructure(p.Rules) || p.Verification.Views == "" && len(p.ViewOrder) == 0 && len(p.Policy.ViewOverrides) == 0) &&
		len(p.Policy.TypeApprovals) == 0 && (len(p.Policy.StructureApprovals) == 0 || IsKingbaseTyped(p.Rules)) && len(p.Policy.Transformations) == 0
}

func (p Plan) buildKingbase(entries []Entry, r profile.Report) (Plan, error) {
	p.Target = kingbaseTarget(p.Target.Namespace, r, p.Rules)
	if IsKingbaseTyped(p.Rules) {
		if !p.structures(entries) {
			p.Blockers = append(p.Blockers, "unmatched_structure_approval")
			p.Executable = false
		}
		if slices.ContainsFunc(entries, func(e Entry) bool { return e.Spool }) {
			p.Chunking.Strategy = "per_table"
		}
	}
	p.DAG = []string{"approve", "capture", "namespace_guard", "transactional_ddl", "load", "verify"}
	p.Preconditions = []string{"recheck_source_identity_and_schema", "freeze_source", "empty_target_namespace", "recheck_target_profile", "verify_empty_strings_each_session", "bounded_whole_value_reads", "preflight_transaction_bytes", "capture_all_column_domains"}
	if PostgresTypes(p.Rules) {
		p.Preconditions = append(p.Preconditions, "postgresql_only_physical_relations", "postgresql_frame_max_1_mib", "native_jsonb_text_comparison")
	}
	if KingbaseStructure(p.Rules) {
		var matched bool
		p.ViewOrder, matched = p.planViews(entries)
		if !matched {
			p.Executable = false
			p.Blockers = append(p.Blockers, "unmatched_view_override")
		}
		p.DAG = []string{"approve", "capture", "namespace_guard", "transactional_ddl", "compile_views", "load", "reconcile_generators", "validate_foreign_keys", "verify"}
		if slices.ContainsFunc(entries, func(e Entry) bool { return e.Counter != nil }) {
			p.Preconditions = append(p.Preconditions, "freeze_generator_allocations", "seal_source_and_column_high_water_marks", "no_target_trial_allocations")
		}
	}
	if !p.kingbasePolicy() {
		p.Blockers = append(p.Blockers, "unsupported_route_policy")
		p.Executable = false
	}
	usedApprovals := 0
	for _, e := range entries {
		if e.Decision == Excluded {
			p.Objects = append(p.Objects, e)
			continue
		}
		ddl, maps, reasons := kingbaseObject(e, p.Rules)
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
			if n := caps["max_bind_parameters"].VerifiedCount; n > 0 && binds > n {
				e.refuse("bind_limit")
			}
			if n := caps["max_statement_bytes"].VerifiedBytes; n > 0 && max(int64(len(ddl)), insert) > n {
				e.refuse("statement_limit")
			}
		}
		if n := caps["max_statement_bytes"].VerifiedBytes; n > 0 && KingbaseStructure(p.Rules) {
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

func kingbaseObject(e Entry, rules string) (string, []Mapping, []string) {
	if KingbaseStructure(rules) {
		switch {
		case e.Kind == "sequence" && e.Counter != nil:
			return e.SequenceDDL(), nil, nil
		case e.Conversion != nil, e.Rule != nil:
			return "", nil, nil
		}
	}
	return kingbaseTable(e, rules)
}

func (p Plan) validKingbase() bool {
	if p.Chunking.Strategy != "integer_key_ranges" && (!IsKingbaseTyped(p.Rules) || p.Chunking.Strategy != "per_table") ||
		p.Executable && (!p.kingbasePolicy() || p.Target.DecimalPrecision < 38 ||
			KingbaseStructure(p.Rules) && !slices.Contains(p.Target.Required, "kingbase_structure_v3") ||
			IsKingbaseTyped(p.Rules) && (p.Target.DecimalPrecision < 1000 || !slices.Contains(p.Target.Required, "kingbase_types_v2"))) {
		return false
	}
	for _, e := range p.Objects {
		if e.Decision == Excluded {
			continue
		}
		_, mappings, reasons := kingbaseObject(e, p.Rules)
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

// KingbaseVerified rechecks evidence even for status and package import,
// where the live PostgreSQL inventory is not available for replanning.
func KingbaseVerified(r profile.Report) bool {
	t := kingbaseTarget("", r, KingbaseRules)
	return len(t.Missing) == 0 && len(t.Unsupported) == 0
}
