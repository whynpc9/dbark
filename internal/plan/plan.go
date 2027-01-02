// Package plan turns an inventory and a verified target profile into an
// offline approval contract. It has no database handles or credential fields.
package plan

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/bundle"
)

const FormatVersion = ViewVersion
const PostgresVersion = 11
const PostgresStructureVersion = 12
const ViewVersion = 10
const BudgetVersion = 9
const PackageVersion = 8
const DirectVersion = 7
const GeneratorVersion = 6
const StructureVersion = 5
const ScopeVersion = 4
const TransformVersion = 3
const CoreVersion = 2
const TransformRules = "sqlserver_dm8_transform_v3"
const Rules = "sqlserver_dm8_core_v2"
const LegacyRules = "sqlserver_dm8_basic_v1"

type Decision string

const (
	Auto             Decision = "auto"
	OverrideRequired Decision = "override_required"
	Excluded         Decision = "excluded"
	Blocked          Decision = "blocked"
	Unverified       Decision = "unverified"
)

type Target struct {
	Kind                   string   `json:"kind"`
	Namespace              string   `json:"namespace"`
	ProfileID              string   `json:"profile_id"`
	EnvironmentFingerprint string   `json:"environment_fingerprint"`
	Required               []string `json:"required_capabilities"`
	Missing                []string `json:"unverified,omitempty"`
	Unsupported            []string `json:"unsupported,omitempty"`
	InlineBytes            int64    `json:"inline_row_budget_bytes,omitempty"`
	DecimalPrecision       int64    `json:"decimal_precision,omitempty"`
}

// Direct describes the cost and publication rule of an unkeyed transfer.
// It is part of the approval hash and is never inferred during recovery.
type Direct struct {
	Strategy       string `json:"strategy"`
	OnInterruption string `json:"before_table_receipt"`
	Publication    string `json:"publication"`
}

type Entry struct {
	catalog.Object
	Conversion       *ViewPlan         `json:"view_plan,omitempty"`
	Direct           *Direct           `json:"direct_transfer,omitempty"`
	Spool            bool              `json:"table_spool,omitempty"`
	TargetName       string            `json:"target_name,omitempty"`
	Names            *NameMap          `json:"name_mapping,omitempty"`
	Bindings         []Binding         `json:"bindings,omitempty"`
	Exclusion        *Exclusion        `json:"exclusion,omitempty"`
	Decision         Decision          `json:"decision"`
	Reasons          []string          `json:"reasons,omitempty"`
	Mappings         []Mapping         `json:"type_mappings,omitempty"`
	BehaviorChanged  bool              `json:"behavior_changed,omitempty"`
	TypeApprovalHash string            `json:"type_approval_hash,omitempty"`
	Counter          *Counter          `json:"target_generator,omitempty"`
	Layout           *Layout           `json:"target_structure,omitempty"`
	Changes          []StructureChange `json:"structure_changes,omitempty"`
}

type Chunking struct {
	Strategy   string `json:"strategy"`
	TargetRows int    `json:"target_rows"`
	MaxBytes   int64  `json:"max_bytes,omitempty"`
}

// Contract is the complete semantic hash input. The linear DAG and primary
// keys are ordered. Object discovery order has no meaning.
type Contract struct {
	DeferredTriggers *DeferredTriggers     `json:"deferred_triggers,omitempty"`
	Prerequisites    *bundle.Prerequisites `json:"prerequisites,omitempty"`

	ViewOrder         []string            `json:"view_order,omitempty"`
	FormatVersion     int                 `json:"format_version"`
	Rules             string              `json:"rules"`
	Executable        bool                `json:"executable"`
	Blockers          []string            `json:"blockers,omitempty"`
	InventoryHash     string              `json:"inventory_hash"`
	Source            catalog.Source      `json:"source"`
	InventoryComplete bool                `json:"inventory_complete"`
	Gaps              []catalog.Gap       `json:"permission_gaps"`
	Target            Target              `json:"target"`
	Scope             *Scope              `json:"scope,omitempty"`
	Policy            config.Policy       `json:"policy"`
	Verification      config.Verification `json:"verification"`
	Chunking          Chunking            `json:"chunking"`
	DAG               []string            `json:"dag"`
	Preconditions     []string            `json:"preconditions"`
	Objects           []Entry             `json:"objects"`
	DDLSHA256         string              `json:"ddl_sha256"`
}

type Plan struct {
	PrerequisiteSQL []byte `json:"encrypted_prerequisites,omitempty"`
	programs        *programs

	Status          string    `json:"status"`
	ReadyForCutover bool      `json:"ready_for_cutover"`
	CreatedAt       time.Time `json:"created_at"`
	DisplayOrder    []string  `json:"display_order,omitempty"`
	PlanHash        string    `json:"plan_hash"`
	Contract
}

func Build(inv catalog.Inventory, c config.Config, r profile.Report) (Plan, error) {
	d := routes[endpoints{c.Source.Kind, c.Target.Kind}]
	return build(inv, c, r, d.version(inv.FormatVersion), buildOptions{deferTriggers: true})
}

// Rebuild never upgrades a previously approved plan during capture,
// recovery or verification.
func (p Plan) Rebuild(inv catalog.Inventory, c config.Config, r profile.Report) (Plan, error) {
	if p.FormatVersion == 1 && p.Source.Kind == "" && p.Target.Kind == "" {
		p.Source.Kind, p.Target.Kind = c.Source.Kind, c.Target.Kind
	}
	if !p.knownVersion() || p.Source.Kind != c.Source.Kind || p.Target.Kind != c.Target.Kind || (p.DeferredTriggers != nil || p.FormatVersion == PrereqVersion || p.Prerequisites != nil) && !p.validScope() {
		return Plan{}, artifact.ErrInvalid
	}
	var next Plan
	var err error
	if p.Prerequisites != nil {
		if p.FormatVersion != PrereqVersion || p.Unlock(c.Security.EncryptionKeyEnv) != nil {
			return Plan{}, artifact.ErrInvalid
		}
		next, err = rebuildPrerequisites(inv, c, r, *p.Prerequisites)
		next.PrerequisiteSQL = p.PrerequisiteSQL
	} else {
		next, err = build(inv, c, r, p.FormatVersion, buildOptions{deferTriggers: p.DeferredTriggers != nil || p.FormatVersion == PrereqVersion})
	}
	if err == nil && !p.DeferredTriggers.equal(next.DeferredTriggers) {
		return Plan{}, artifact.ErrInvalid
	}
	return next, err
}

// Build options are independent inputs. Deferrals always come from the
// current inventory and its approvals, never from the previous plan.
type buildOptions struct {
	deferTriggers bool
	prereq        *bundle.Prerequisites
}

func build(inv catalog.Inventory, c config.Config, r profile.Report, version int, opts buildOptions) (Plan, error) {
	route := routes[endpoints{c.Source.Kind, c.Target.Kind}]
	rules := route.rule(version, len(c.Policy.Transformations) > 0)
	if rules == "" || crossVersion(version) && inv.FormatVersion != route.inventory {
		return Plan{}, artifact.ErrInvalid
	}
	c.Source.ExpectedObjects = slices.Clone(c.Source.ExpectedObjects)
	c.Target.SchemaMappings = slices.Clone(c.Target.SchemaMappings)
	c.Policy.Exclusions = slices.Clone(c.Policy.Exclusions)
	c.Policy.StructureApprovals = slices.Clone(c.Policy.StructureApprovals)
	if c.Policy.PrefixApproval != nil {
		approval := *c.Policy.PrefixApproval
		c.Policy.PrefixApproval = &approval
	}
	if version < ViewVersion && (len(c.Policy.ViewOverrides) > 0 || c.Verification.Views != "") || c.NormalizeScope() != nil || version < StructureVersion && len(c.Policy.StructureApprovals) > 0 ||
		version < ScopeVersion && (c.Source.ExpectedObjects != nil || len(c.Target.SchemaMappings) > 0 || len(c.Policy.Exclusions) > 0 || c.Policy.PrefixApproval != nil) {
		return Plan{}, artifact.ErrInvalid
	}
	c.Policy.Transformations = slices.Clone(c.Policy.Transformations)
	if c.Policy.AllowLossy || version == 1 && len(c.Policy.TypeApprovals) != 0 ||
		(rules == TransformRules) != (len(c.Policy.Transformations) != 0) || c.Policy.NormalizeTransformations() != nil {
		return Plan{}, artifact.ErrInvalid
	}
	c.Policy.TypeApprovals = slices.Clone(c.Policy.TypeApprovals)
	slices.Sort(c.Policy.TypeApprovals)
	schemas := slices.Clone(c.Source.Schemas)
	slices.Sort(schemas)
	if !Supports(c.Source.Kind, c.Target.Kind) || c.Source.Kind != inv.Source.Kind ||
		!slices.Equal(inv.Source.Schemas, schemas) {
		return Plan{}, artifact.ErrInvalid
	}
	p := Plan{Status: "planned", CreatedAt: time.Now().UTC(), Contract: Contract{
		Prerequisites: opts.prereq, FormatVersion: version, Rules: rules, Executable: len(inv.Objects) > 0,
		InventoryHash: inv.InventoryHash, Source: inv.Source, InventoryComplete: inv.Complete, Gaps: inv.Gaps,
		Target: Target{Namespace: c.Target.Namespace, ProfileID: r.Profile.ID}, Policy: c.Policy, Verification: c.Verification, Chunking: Chunking{Strategy: "integer_key_ranges", TargetRows: c.Limits.ChunkTargetRows},
		DAG: []string{"approve", "capture", "namespace_guard", "control_tables", "create_tables", "load", "verify"},
		Preconditions: []string{"recheck_source_identity_and_schema", "freeze_source", "empty_target_namespace",
			"recheck_target_profile", "exact_value_and_row_sizes", "fixed_character_width_matches"},
		Objects: make([]Entry, 0, len(inv.Objects)),
	}}
	if version >= BudgetVersion {
		p.Chunking.MaxBytes = c.Limits.ChunkMaxBytes
		p.Preconditions = append(p.Preconditions, "bounded_whole_value_reads", "preflight_transaction_bytes")
	}
	if version >= CoreVersion {
		p.Preconditions = append(p.Preconditions, "capture_all_column_domains")
	}
	if rules == TransformRules {
		p.Preconditions = append(p.Preconditions, "approved_source_transformations", "verify_stored_projection")
	}
	requests := indexTransformations(c.Policy.Transformations)
	usedApprovals := 0
	byName := map[string]int{}
	from := map[string]bool{}
	var entries []Entry
	if version >= ScopeVersion {
		wantVersion := catalog.ScopeVersion
		if version >= StructureVersion {
			wantVersion = catalog.StructureVersion
			p.DAG = []string{"approve", "capture", "namespace_guard", "control_tables", "create_tables", "load", "validate_foreign_keys", "verify"}
		}
		if version >= GeneratorVersion {
			wantVersion = catalog.GeneratorVersion
			if version >= ViewVersion {
				wantVersion = catalog.FormatVersion
				if version == PrereqVersion {
					wantVersion = catalog.PrereqVersion
				} else if crossVersion(version) {
					wantVersion = route.inventory
				} else if version == PostgresVersion {
					wantVersion = catalog.PostgresVersion
				} else if version == PostgresStructureVersion {
					wantVersion = catalog.PostgresStructureVersion
				}
			}
			p.DAG = []string{"approve", "capture", "namespace_guard", "control_tables", "create_sequences", "create_tables", "load", "validate_foreign_keys", "reconcile_generators", "verify"}
		}
		if inv.FormatVersion != wantVersion || inv.Discovery == nil ||
			(c.Source.ExpectedObjects == nil) != (inv.Discovery.Expected == nil) || !slices.Equal(c.Source.ExpectedObjects, inv.Discovery.Expected) {
			return Plan{}, artifact.ErrInvalid
		}
		p.Scope = newScope(inv, c.Target.SchemaMappings, r, rules)
		var err error
		entries, p.Scope.Prefix, p.Blockers, err = p.decideScope(inv.Objects)
		if err != nil {
			return Plan{}, err
		}
	} else {
		for _, o := range inv.Objects {
			entry := Entry{Object: o, Decision: Auto}
			if o.Kind == "table" {
				entry.TargetName = quote(c.Target.Namespace) + "." + quote(o.Name)
				byName[o.Name]++
				from[o.Schema] = true
			}
			entries = append(entries, entry)
		}
	}
	if opts.prereq != nil {
		p.DAG = slices.Insert(p.DAG, slices.Index(p.DAG, "control_tables"), "prerequisite_functions")
		p.Preconditions = append(p.Preconditions, "authenticated_prerequisites", "function_creation_privilege", "read_back_prerequisite_functions")
	}
	var included []catalog.Object
	for _, o := range entries {
		if o.Decision != Excluded {
			included = append(included, o.Object)
		}
	}
	if len(included) == 0 {
		p.Blockers = append(p.Blockers, "empty_scope")
	}
	if len(p.Blockers) > 0 || !inv.Complete {
		p.Executable = false
	}
	if p.PostgresSource() {
		if len(inv.Discovery.LargeObjects) > 0 {
			p.Blockers = append(p.Blockers, "large_object_content_mapping_required")
			p.Executable = false
		}
		if c.Source.AuditFile != "" {
			p.Blockers = append(p.Blockers, "unsupported_source_audit")
			p.Executable = false
		}
	}
	if rules == PostgresDM8Rules && !p.crossPolicy() {
		p.Blockers = append(p.Blockers, "unsupported_route_policy")
		p.Executable = false
	}
	if IsOceanBase(rules) {
		return p.buildOceanBase(entries, r)
	}
	if IsKingbase(rules) {
		return p.buildKingbase(entries, r)
	}
	if PostgresTypes(rules) {
		p.Preconditions = append(p.Preconditions, "postgresql_only_physical_relations", "postgresql_frame_max_1_mib")
	}
	target := dm8Target(c.Target.Namespace, r, included, version, rules)
	p.Target = target
	if opts.deferTriggers {
		p.DeferredTriggers = p.triggerDeferrals(entries)
	}
	if version >= StructureVersion && !p.structures(entries) {
		p.Blockers = append(p.Blockers, "unmatched_structure_approval")
		p.Executable = false
	}
	if version >= ViewVersion {
		var matched bool
		p.ViewOrder, matched = p.planViews(entries)
		if !matched {
			p.Blockers = append(p.Blockers, "unmatched_view_override")
			p.Executable = false
		}
		if len(p.ViewOrder) > 0 {
			p.DAG = slices.Insert(p.DAG, slices.Index(p.DAG, "load"), "precompile_views")
			p.DAG = slices.Insert(p.DAG, slices.Index(p.DAG, "verify"), "create_views")
			p.Preconditions = append(p.Preconditions, "view_creation_privilege", "compile_views_before_load", "read_back_view_dependencies")
		}
	}
	if version >= GeneratorVersion && slices.ContainsFunc(included, func(o catalog.Object) bool { return o.Generator != nil }) {
		p.Preconditions = append(p.Preconditions, "freeze_generator_allocations", "seal_source_and_column_high_water_marks", "no_target_trial_allocations")
	}
	if slices.ContainsFunc(entries, func(e Entry) bool { return e.Direct != nil }) {
		p.Chunking.Strategy = "per_table"
		p.DAG = slices.Insert(p.DAG, slices.Index(p.DAG, "validate_foreign_keys"), "verify_staging", "publish_generations", "build_deferred_structures")
		p.Preconditions = append(p.Preconditions, "space_for_retained_generations", "full_scan_before_rename")
	}
	if slices.ContainsFunc(entries, func(e Entry) bool { return e.Spool }) {
		p.Chunking.Strategy = "per_table"
		p.DAG = slices.Insert(p.DAG, slices.Index(p.DAG, "namespace_guard"), "seal_table_spools")
		p.Preconditions = append(p.Preconditions, "encrypted_table_spool", "independent_source_proof")
	}
	for _, entry := range entries {
		if entry.Decision == Excluded {
			p.Objects = append(p.Objects, entry)
			continue
		}
		o := entry.Object
		var ddl string
		var reasons []string
		if entry.Kind == "sequence" && entry.Counter != nil {
			ddl = entry.SequenceDDL()
		} else if o.Rule == nil && entry.Conversion == nil {
			ddl, reasons = tableDDL(target.Namespace, p.dataTable(entry), entry.Layout, entry.Counter, nil, version, entry.Direct != nil, entry.Spool)
		}
		for _, reason := range entry.Reasons {
			if !slices.Contains(reasons, reason) {
				reasons = append(reasons, reason)
			}
		}
		entry.Reasons = nil
		var pending, pendingLoss bool
		if version >= CoreVersion && o.Kind == "table" {
			var err error
			pending, err = entry.mapTypes(target, c.Policy.TypeApprovals, rules)
			if err != nil {
				return Plan{}, err
			}
			for _, m := range entry.Mappings {
				if m.Decision == Blocked && m.Target != "" {
					reasons = append(reasons, "target_type_range")
					break
				}
			}
			if entry.TypeApprovalHash != "" && !pending {
				usedApprovals++
			}
			if len(requests) != 0 {
				var invalid bool
				pendingLoss, invalid, err = entry.bindTransformations(target, requests)
				if err != nil {
					return Plan{}, err
				}
				if invalid {
					reasons = append(reasons, "incompatible_transformation")
				}
			}
		}
		entry.BehaviorChanged = entry.TypeApprovalHash != "" || len(entry.Changes) > 0
		caps := r.Profile.Capabilities
		binds, statement := int64(len(o.Columns)), int64(len(ddl))
		if entry.Conversion != nil {
			binds, statement = 0, entry.Conversion.StatementBytes
		}
		if version >= BudgetVersion && o.Kind == "table" {
			var insert int64
			binds, insert = entry.writeShape()
			statement = max(statement, insert)
		}
		if n := caps["max_bind_parameters"].VerifiedCount; n > 0 && binds > n {
			reasons = append(reasons, "bind_limit")
		}
		if n := caps["max_statement_bytes"].VerifiedBytes; n > 0 && statement > n {
			reasons = append(reasons, "statement_limit")
		}
		if o.Kind == "table" && byName[o.Name] > 1 {
			reasons = append(reasons, "name_collision")
		}
		if len(target.Unsupported) > 0 {
			reasons = append(reasons, "unsupported_capability")
		}
		switch {
		case entry.Exclusion != nil:
			entry.Decision, entry.Reasons = OverrideRequired, append(reasons, "exclusion_approval_required")
		case len(reasons) > 0:
			entry.Decision, entry.Reasons = Blocked, reasons
		case len(from) > 1:
			entry.Decision, entry.Reasons = OverrideRequired, []string{"schema_mapping_required"}
		case slices.Contains(p.Blockers, "schema_mapping_required") || slices.Contains(p.Blockers, "prefix_approval_required"):
			entry.Decision, entry.Reasons = OverrideRequired, slices.Clone(p.Blockers)
		case !inv.Complete || len(target.Missing) > 0:
			entry.Decision = Unverified
			if !inv.Complete {
				entry.Reasons = append(entry.Reasons, "incomplete_inventory")
			}
			if len(target.Missing) > 0 {
				entry.Reasons = append(entry.Reasons, "target_evidence_required")
			}
		case pending || pendingLoss || entry.structurePending():
			entry.Decision = OverrideRequired
			if entry.structurePending() {
				entry.Reasons = append(entry.Reasons, "structure_approval_required")
			}
			if pending {
				entry.Reasons = append(entry.Reasons, "type_behavior_approval_required")
			}
			if pendingLoss {
				entry.Reasons = append(entry.Reasons, "transformation_approval_required")
			}
		}
		if entry.Decision != Auto {
			p.Executable = false
		} else if p.Scope != nil {
			p.Scope.Coverage.Approved = append(p.Scope.Coverage.Approved, entry.StableID)
		}
		p.Objects = append(p.Objects, entry)
	}
	if p.Scope != nil {
		slices.Sort(p.Scope.Coverage.Approved)
	}
	if usedApprovals != len(c.Policy.TypeApprovals) {
		p.Executable = false
		p.Blockers = append(p.Blockers, "unmatched_type_approval")
	}
	if len(requests) != 0 {
		p.Executable = false
		p.Blockers = append(p.Blockers, "unmatched_transformation")
	}
	return p.finish()
}

func (p Plan) finish() (Plan, error) {
	if !p.Executable {
		p.Status = "blocked"
	}
	ddl, err := p.DDL()
	if err != nil {
		return Plan{}, err
	}
	p.DDLSHA256 = artifact.SHA256(ddl)
	p.PlanHash, err = p.Hash()
	return p, err
}

func (c Contract) ordered() []Entry {
	entries := slices.Clone(c.Objects)
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.StableID, b.StableID) })
	return entries
}

func (c Contract) Hash() (string, error) {
	if c.Scope != nil {
		scope := *c.Scope
		scope.Environment = scope.Environment.ForHash()
		c.Scope = &scope
	}
	c.Objects = c.ordered()
	for i, o := range c.Objects {
		if o.StableID == "" || (i > 0 && o.StableID == c.Objects[i-1].StableID) {
			return "", artifact.ErrInvalid
		}
	}
	return artifact.Hash(c)
}

// CreateTable renders exactly one statement, even for names containing semicolons.
func (c Contract) CreateTable(o Entry) (string, error) {
	return c.table(o, nil)
}

// CreateSeededTable materializes the approved identity placeholder only
// after the seed has been computed and sealed against this table.
func (c Contract) CreateSeededTable(o Entry, seed int64) (string, error) {
	if o.Counter == nil || o.Kind != "table" || seed < o.Counter.Minimum || seed > o.Counter.Maximum {
		return "", artifact.ErrInvalid
	}
	return c.table(o, &seed)
}

func (c Contract) table(o Entry, seed *int64) (string, error) {
	if o.TargetName != quote(c.Target.Namespace)+"."+quote(o.PhysicalName()) || (o.Decision != Auto && o.Decision != Unverified) ||
		o.Names != nil && len(o.Names.Columns) != len(o.Columns) {
		return "", artifact.ErrInvalid
	}
	if IsOceanBase(c.Rules) {
		ddl, _, reasons := oceanObject(o, c.Rules)
		if seed != nil || len(reasons) > 0 || ddl == "" {
			return "", artifact.ErrInvalid
		}
		return ddl, nil
	}
	if IsKingbase(c.Rules) {
		ddl, _, reasons := kingbaseTable(o, c.Rules)
		if seed != nil || len(reasons) > 0 {
			return "", artifact.ErrInvalid
		}
		return ddl, nil
	}
	sql, reasons := tableDDL(c.Target.Namespace, c.dataTable(o), o.Layout, o.Counter, seed, c.FormatVersion, o.Direct != nil, o.Spool)
	if len(reasons) > 0 {
		return "", artifact.ErrInvalid
	}
	return sql, nil
}

// DDL is derived only from typed catalog fields. Blocked objects never
// generate partial CREATE statements. Unverified DDL is for review only.
func (c Contract) DDL() ([]byte, error) {
	var sequences, ddl, local, deferred strings.Builder
	omit := c.omittedTables()
	for _, o := range c.ordered() {
		switch o.Decision {
		case Excluded:
			if o.Exclusion == nil || !o.Exclusion.Approved {
				return nil, artifact.ErrInvalid
			}
			continue
		case Blocked, OverrideRequired:
			continue
		case Auto, Unverified:
			if o.Conversion != nil || o.Rule != nil || omit[o.PhysicalName()] {
				continue
			}
			if o.Kind == "sequence" {
				if o.Counter == nil || o.TargetName != quote(c.Target.Namespace)+"."+quote(o.PhysicalName()) {
					return nil, artifact.ErrInvalid
				}
				sequences.WriteString(o.SequenceDDL())
				if owner := o.Counter.Owner; owner != nil && !omit[owner.Table] {
					local.WriteString(o.SequenceOwnership())
				}
				continue
			}
			sql, err := c.CreateTable(o)
			if err != nil {
				return nil, err
			}
			ddl.WriteString(sql)
			steps, err := o.StructureSteps()
			if err != nil {
				return nil, err
			}
			for _, step := range steps {
				if step.Deferred && !step.Foreign {
					local.WriteString(step.SQL)
				} else if step.Deferred {
					deferred.WriteString(step.SQL)
				} else {
					ddl.WriteString(step.SQL)
				}
			}
		default:
			return nil, artifact.ErrInvalid
		}
	}
	ddl.WriteString(local.String())
	ddl.WriteString(deferred.String())
	if err := c.appendViews(&ddl, omit); err != nil {
		return nil, err
	}
	return []byte(sequences.String() + ddl.String()), nil
}

func (p Plan) verify(expected string, ddl []byte) error {
	hash, err := p.Hash()
	if err != nil || hash != expected || hash != p.PlanHash || !p.knownVersion() || p.Policy.AllowLossy ||
		p.ReadyForCutover || (p.Executable && p.Status != "planned") || (!p.Executable && p.Status != "blocked") ||
		p.DDLSHA256 != artifact.SHA256(ddl) {
		return artifact.ErrInvalid
	}
	if !p.validPrerequisites() || !p.validScope() || !p.validTransformations() ||
		p.FormatVersion >= BudgetVersion && p.Chunking.MaxBytes <= 0 ||
		p.FormatVersion < BudgetVersion && p.Chunking.MaxBytes != 0 {
		return artifact.ErrInvalid
	}
	if p.FormatVersion == 1 {
		if len(p.Policy.TypeApprovals) != 0 || p.Target.InlineBytes != 0 || p.Target.DecimalPrecision != 0 {
			return artifact.ErrInvalid
		}
		for _, o := range p.Objects {
			if len(o.Mappings) != 0 || o.BehaviorChanged || o.TypeApprovalHash != "" {
				return artifact.ErrInvalid
			}
		}
	}
	if p.Executable {
		if crossVersion(p.FormatVersion) && !p.crossPolicy() {
			return artifact.ErrInvalid
		}
		if len(p.Blockers) > 0 || !p.InventoryComplete || len(p.Gaps) != 0 || len(p.Objects) == 0 ||
			p.FormatVersion >= CoreVersion && p.Target.InlineBytes <= 0 ||
			p.Target.ProfileID == "" || len(p.Target.Missing) > 0 || len(p.Target.Unsupported) > 0 {
			return artifact.ErrInvalid
		}
		usedApprovals := 0
		for _, o := range p.Tables() {
			if o.TypeApprovalHash != "" {
				usedApprovals++
			}
			if o.Decision != Auto || len(o.Reasons) > 0 {
				return artifact.ErrInvalid
			}
			if p.FormatVersion >= CoreVersion {
				if len(o.Mappings) != len(o.Columns) || o.BehaviorChanged != (o.TypeApprovalHash != "" || len(o.Changes) > 0) ||
					o.TypeApprovalHash != "" && !slices.Contains(p.Policy.TypeApprovals, o.TypeApprovalHash) {
					return artifact.ErrInvalid
				}
				for i, m := range o.Mappings {
					if m.Decision != Auto || m.Rules != p.Rules ||
						p.FormatVersion >= StructureVersion && (m.Column != o.Columns[i].Ordinal || (m.Bind == "generated_read_only") == o.Writable(m.Column)) {
						return artifact.ErrInvalid
					}
				}
			}
		}
		if crossVersion(p.FormatVersion) && usedApprovals != len(p.Policy.TypeApprovals) {
			return artifact.ErrInvalid
		}
	}
	return nil
}

// Publish creates the completion marker last and never reuses a directory.
func (p Plan) Publish(dir string) error {
	ddl, err := p.DDL()
	if err != nil || p.verify(p.PlanHash, ddl) != nil {
		return artifact.ErrInvalid
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil || len(data) >= catalog.MaxBytes || len(ddl) > catalog.MaxBytes {
		return artifact.ErrInvalid
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err := artifact.WriteNew(filepath.Join(dir, "ddl.sql"), ddl); err != nil {
		return err
	}
	return artifact.WriteNew(filepath.Join(dir, "plan.json"), append(data, '\n'))
}

// Read checks the reviewer's expected digest and the sibling SQL.
// The caller must still check Executable and enforce every precondition.
func Read(path, expected string) (Plan, error) {
	data, err := artifact.ReadFile(path, catalog.MaxBytes)
	var p Plan
	if err != nil || artifact.Decode(data, &p) != nil {
		return Plan{}, artifact.ErrInvalid
	}
	ddl, err := artifact.ReadFile(filepath.Join(filepath.Dir(path), "ddl.sql"), catalog.MaxBytes)
	if err != nil || p.verify(expected, ddl) != nil {
		return Plan{}, artifact.ErrInvalid
	}
	rendered, err := p.DDL()
	if err != nil || !bytes.Equal(ddl, rendered) {
		return Plan{}, artifact.ErrInvalid
	}
	p.Objects = p.ordered()
	return p, nil
}

// Embedded re-renders the typed contract from an authenticated package.
// The approved digest covers the SQL hash as well as every mapping.
func (p Plan) Embedded(expected string) (Plan, error) {
	if hash, err := p.Hash(); err != nil || expected != hash || p.PlanHash != expected || !p.Executable || p.FormatVersion < PackageVersion {
		return Plan{}, artifact.ErrInvalid
	}
	sql, err := p.DDL()
	if err != nil || p.verify(expected, sql) != nil {
		return Plan{}, artifact.ErrInvalid
	}
	p.Objects = p.ordered()
	return p, nil
}
