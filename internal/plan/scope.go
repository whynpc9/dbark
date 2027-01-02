package plan

import (
	"reflect"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/profile"
)

const nameRules = "dm8_quoted_utf8_128_nfkc_fold_v1"

type Approval struct {
	Ref      string `json:"approval_ref"`
	Hash     string `json:"approval_hash"`
	Approved bool   `json:"approved"`
}

type Exclusion struct {
	ObjectID string `json:"object_id"`
	Reason   string `json:"reason"`
	Approval
}

// The report uses stable IDs, which are resolved against the protected
// inventory. Unknown database coverage is never inferred from selected rows.
type Coverage struct {
	Basis    string   `json:"expectation_basis"`
	Expected []string `json:"database_expected"`
	Observed []string `json:"database_observed"`
	Outside  []string `json:"outside_selected_schemas"`
	Approved []string `json:"approved_scope"`
}

type Scope struct {
	Rules       string                 `json:"name_rules"`
	Schemas     []config.SchemaMapping `json:"schema_mappings,omitempty"`
	Prefix      *Approval              `json:"prefix_approval,omitempty"`
	Coverage    Coverage               `json:"coverage"`
	Environment catalog.Environment    `json:"source_environment"`
	Unverified  []string               `json:"unverified"`
}

func newScope(inv catalog.Inventory, mappings []config.SchemaMapping, r profile.Report, rules string) *Scope {
	d := inv.Discovery
	s := &Scope{Rules: nameRules, Schemas: mappings, Environment: d.Environment,
		Unverified: slices.Clone(d.Environment.Unverified)}
	if IsOceanBase(rules) {
		s.Rules = oceanNames
	}
	if IsKingbase(rules) {
		s.Rules = kingbaseNames
	}
	v := &s.Coverage
	v.Observed, v.Expected, v.Outside, v.Approved = []string{}, []string{}, []string{}, []string{}
	v.Basis = "visible_catalog"
	for _, k := range d.Database {
		id := k.ID(inv.Source)
		v.Observed = append(v.Observed, id)
		if len(inv.Source.Schemas) > 0 && !slices.Contains(inv.Source.Schemas, k.Schema) {
			v.Outside = append(v.Outside, id)
		}
	}
	slices.Sort(v.Observed)
	slices.Sort(v.Outside)
	if d.Expected == nil {
		v.Expected = slices.Clone(v.Observed)
	} else {
		v.Basis = "operator_checklist"
		for _, k := range d.Expected {
			v.Expected = append(v.Expected, k.ID(inv.Source))
		}
		slices.Sort(v.Expected)
	}
	e := r.Profile.Environment
	for key, missing := range map[string]bool{
		"target_version": e.ProductVersion == "" || e.ProductVersion == "unverified",
		"target_mode":    e.Mode == "" || e.Mode == "unverified", "target_encoding": e.Settings["encoding"] == "",
		"target_collation": e.Settings["collation"] == "", "target_time_zone": e.Settings["session_timezone"] == "",
		"target_driver": e.Driver.SHA256 == "", "target_tls": !r.Tested("tls_verify"),
		"target_client_platform": e.OS == "" || e.Arch == "", "target_driver_redistribution": !r.Tested("redistribution_license"),
	} {
		if missing {
			s.Unverified = append(s.Unverified, key)
		}
	}
	slices.Sort(s.Unverified)
	return s
}

// Tables is the sole projection from approval order to execution order.
// Indexes and constraints are executed with their parent, never scanned.
func (c Contract) Tables() []Entry {
	if len(c.Policy.Exclusions) == 0 && c.FormatVersion < StructureVersion {
		return c.Objects
	}
	return slices.DeleteFunc(slices.Clone(c.Objects), func(e Entry) bool { return e.Decision == Excluded || e.Kind != "table" })
}

type scopeInput struct {
	Rules, Inventory, Namespace, Profile string
	Mappings                             []config.SchemaMapping
}

func (p Contract) decideScope(objects []catalog.Object) ([]Entry, *Approval, []string, error) {
	var blockers []string
	input := scopeInput{p.Scope.Rules, p.InventoryHash, p.Target.Namespace, p.Target.ProfileID, p.Scope.Schemas}
	schemas := map[string]bool{}
	for _, schema := range p.Source.Schemas {
		schemas[schema] = true
	}
	for _, o := range objects {
		schemas[o.Schema] = true
	}
	prefixes := map[string]string{}
	seen := map[string]bool{}
	needsPrefix := len(schemas) > 1
	invalid := false
	for _, m := range p.Scope.Schemas {
		if !schemas[m.Source] {
			invalid = true
		}
		prefixes[m.Source] = m.Prefix
		if m.Prefix != "" {
			needsPrefix = true
		}
		key := fold(m.Prefix)
		if seen[key] || len(schemas) > 1 && m.Prefix == "" {
			invalid = true
		}
		seen[key] = true
	}
	if invalid || len(prefixes) != len(schemas) {
		blockers = append(blockers, "schema_mapping_required")
	}
	var prefix *Approval
	a := p.Policy.PrefixApproval
	if needsPrefix && a != nil {
		hash, err := artifact.Hash(struct {
			Scope scopeInput
			Ref   string
		}{input, a.Ref})
		if err != nil {
			return nil, nil, nil, err
		}
		prefix = &Approval{a.Ref, hash, a.Hash == hash}
	}
	if needsPrefix && (prefix == nil || !prefix.Approved) {
		blockers = append(blockers, "prefix_approval_required")
	}
	if !needsPrefix && a != nil {
		blockers = append(blockers, "unmatched_prefix_approval")
	}
	requests := map[string]config.Exclusion{}
	for _, e := range p.Policy.Exclusions {
		requests[e.ObjectID] = e
	}
	entries := make([]Entry, len(objects))
	before, after := map[string]*Entry{}, map[string]*Entry{}
	for i, obj := range objects {
		o := &entries[i]
		*o = Entry{Object: obj, Decision: Auto}
		pre := prefixes[o.Schema]
		if (KingbaseStructure(p.Rules) || IsOceanBase(p.Rules) || p.postgresStructure()) && o.Rule != nil {
			// Constraint and default names are table-local in PostgreSQL.
			// Reserve a deterministic relation name for backing indexes too.
			o.Names = &NameMap{Name: "dbk_rule_" + artifact.SHA256([]byte(o.StableID))[:32]}
			o.TargetName = quote(p.Target.Namespace) + "." + quote(o.Names.Name)
		} else if IsOceanBase(p.Rules) {
			o.oceanNames(p.Target.Namespace, pre)
		} else if IsKingbase(p.Rules) {
			o.kingbaseNames(p.Target.Namespace, pre)
		} else {
			o.planNames(p.Target.Namespace, pre)
		}
		if request, ok := requests[o.StableID]; ok {
			delete(requests, o.StableID)
			hash, err := artifact.Hash(struct {
				Scope                          scopeInput
				Object, Structure, Reason, Ref string
			}{
				input, obj.StableID, obj.Fingerprint, request.Reason, request.Ref})
			if err != nil {
				return nil, nil, nil, err
			}
			o.Exclusion = &Exclusion{obj.StableID, request.Reason, Approval{request.Ref, hash, hash == request.Hash}}
			if o.Exclusion.Approved {
				o.Decision, o.Reasons = Excluded, nil
				continue
			}
		}
		collide := func(index map[string]*Entry, candidate string) {
			key := fold(candidate)
			if other := index[key]; other != nil {
				other.refuse("name_collision")
				o.refuse("name_collision")
			} else {
				index[key] = o
			}
		}
		if !KingbaseStructure(p.Rules) && !IsOceanBase(p.Rules) && !p.postgresStructure() || o.Rule == nil {
			collide(before, pre+o.Name)
		}
		collide(after, o.Names.Name)
	}
	if len(requests) > 0 {
		blockers = append(blockers, "unmatched_exclusion")
	}
	p.bindReferences(entries)
	return entries, prefix, blockers, nil
}

// Check the typed projection before rendering or using it. Live execution
// additionally rebuilds the inventory and all decisions from the configuration.
func (p Plan) validScope() bool {
	if p.DeferredTriggers != nil && (p.FormatVersion < ViewVersion || p.Source.Kind != "sqlserver" || p.Target.Kind != "dm8") {
		return false
	}
	if p.FormatVersion < ViewVersion && (len(p.ViewOrder) > 0 || len(p.Policy.ViewOverrides) > 0 || p.Verification.Views != "" || slices.ContainsFunc(p.Objects, func(o Entry) bool { return o.View != nil || o.Conversion != nil })) {
		return false
	}

	direct := slices.ContainsFunc(p.Objects, func(o Entry) bool { return o.Direct != nil })
	spool := slices.ContainsFunc(p.Objects, func(o Entry) bool { return o.Spool })
	if direct && p.FormatVersion < DirectVersion || spool && p.FormatVersion < PackageVersion || (p.Chunking.Strategy == "per_table") != (direct || spool) {
		return false
	}
	if p.FormatVersion < GeneratorVersion && slices.ContainsFunc(p.Objects, func(o Entry) bool { return o.HasGenerator() || o.Counter != nil }) {
		return false
	}
	if p.FormatVersion < StructureVersion {
		if len(p.Policy.StructureApprovals) != 0 || slices.ContainsFunc(p.Objects, func(o Entry) bool {
			return o.HasStructure() || o.Layout != nil || len(o.Changes) != 0
		}) {
			return false
		}
	}
	if p.FormatVersion < ScopeVersion {
		if p.Scope != nil || len(p.Policy.Exclusions) > 0 || p.Policy.PrefixApproval != nil {
			return false
		}
		for _, o := range p.Objects {
			if o.Names != nil || o.Exclusion != nil || o.Decision == Excluded || len(o.Bindings) > 0 || len(o.Dependencies) > 0 || o.DefinitionDigest != "" {
				return false
			}
		}
		return true
	}
	kingbase := IsKingbase(p.Rules)
	if p.Scope == nil {
		return false
	}
	switch {
	case kingbase:
		if p.Scope.Rules != kingbaseNames || !p.validKingbase() {
			return false
		}
	case IsOceanBase(p.Rules):
		if p.Scope.Rules != oceanNames || !p.validOceanBase() {
			return false
		}
	default:
		if p.Scope.Rules != nameRules {
			return false
		}
	}
	c := config.Config{Policy: p.Policy}
	c.Policy.Exclusions = slices.Clone(c.Policy.Exclusions)
	c.Policy.StructureApprovals = slices.Clone(c.Policy.StructureApprovals)
	c.Target.SchemaMappings = slices.Clone(p.Scope.Schemas)
	if c.NormalizeScope() != nil || !slices.Equal(c.Policy.Exclusions, p.Policy.Exclusions) ||
		!slices.Equal(c.Policy.StructureApprovals, p.Policy.StructureApprovals) || !slices.Equal(c.Target.SchemaMappings, p.Scope.Schemas) {
		return false
	}
	objects := make([]catalog.Object, len(p.Objects))
	for i, o := range p.Objects {
		objects[i] = o.Object
	}
	want, prefix, blockers, err := p.decideScope(objects)
	if err != nil || !reflect.DeepEqual(prefix, p.Scope.Prefix) || p.Executable && len(blockers) != 0 {
		return false
	}
	if (p.DeferredTriggers != nil || p.FormatVersion == PrereqVersion) && !p.DeferredTriggers.equal(p.triggerDeferrals(want)) {
		return false
	}
	if p.FormatVersion >= StructureVersion && !p.structures(want) && p.Executable {
		return false
	}
	if (!kingbase || KingbaseStructure(p.Rules)) && p.FormatVersion >= ViewVersion {
		order, matched := p.planViews(want)
		if !slices.Equal(order, p.ViewOrder) || p.Executable && !matched {
			return false
		}
	}
	active := []string{}
	observed := slices.Clone(p.Scope.Coverage.Outside)
	for i, o := range p.Objects {
		w := want[i]
		if p.Rules == PostgresDM8Rules && w.Kind == "table" && w.Decision != Excluded {
			pending, err := w.mapTypes(p.Target, p.Policy.TypeApprovals, p.Rules)
			if err != nil || !reflect.DeepEqual(w.Mappings, o.Mappings) || w.TypeApprovalHash != o.TypeApprovalHash ||
				o.BehaviorChanged != (w.TypeApprovalHash != "" || len(w.Changes) > 0) ||
				p.Executable && (pending || slices.ContainsFunc(w.Mappings, func(m Mapping) bool { return m.Decision != Auto })) {
				return false
			}
		}
		if !reflect.DeepEqual(o.Conversion, w.Conversion) || o.Spool != w.Spool || !reflect.DeepEqual(o.Direct, w.Direct) || !reflect.DeepEqual(o.Counter, w.Counter) || !reflect.DeepEqual(o.Layout, w.Layout) || !reflect.DeepEqual(o.Changes, w.Changes) ||
			p.Executable && o.Decision != Excluded && (o.Decision != Auto || w.structurePending() || len(o.Reasons) != 0 ||
				o.Kind != "table" && (o.Rule == nil && o.Counter == nil && o.Conversion == nil || o.BehaviorChanged != (len(o.Changes) > 0))) {
			return false
		}
		if !reflect.DeepEqual(o.Names, w.Names) || !reflect.DeepEqual(o.Bindings, w.Bindings) || o.TargetName != w.TargetName ||
			!reflect.DeepEqual(o.Exclusion, w.Exclusion) || (o.Decision == Excluded) != (w.Decision == Excluded) ||
			o.Decision == Excluded && (len(o.Mappings) != 0 || len(o.Reasons) != 0 || o.TypeApprovalHash != "" || o.BehaviorChanged) ||
			p.Executable && (len(w.Reasons) > 0 || w.Exclusion != nil && !w.Exclusion.Approved) {
			return false
		}
		if o.Decision == Auto {
			active = append(active, o.StableID)
		}
		observed = append(observed, o.StableID)
	}
	slices.Sort(active)
	slices.Sort(observed)
	coverage := p.Scope.Coverage
	return slices.Equal(active, coverage.Approved) && slices.Equal(observed, coverage.Observed) &&
		(!p.Executable || len(active) > 0 && slices.Equal(coverage.Expected, observed))
}

func (c Contract) ScopeCoverage() Coverage {
	if c.Scope != nil {
		return c.Scope.Coverage
	}
	v := Coverage{Basis: "legacy_selected_only", Expected: []string{}, Observed: []string{}, Outside: []string{}, Approved: []string{}}
	for _, o := range c.Objects {
		v.Approved = append(v.Approved, o.StableID)
	}
	return v
}

// MatchesSourceScope checks the local inputs to inventory discovery. A
// different selection or checklist can change the hash of an unchanged DB.
func (p Plan) MatchesSourceScope(src config.Source) bool {
	schemas := slices.Clone(src.Schemas)
	slices.Sort(schemas)
	if src.Kind != p.Source.Kind || !slices.Equal(schemas, p.Source.Schemas) {
		return false
	}
	checklist := src.ExpectedObjects
	if p.Scope == nil {
		return p.FormatVersion < ScopeVersion && checklist == nil
	}
	if (checklist != nil) != (p.Scope.Coverage.Basis == "operator_checklist") {
		return false
	}
	if checklist != nil {
		ids := make([]string, 0, len(checklist))
		for _, key := range checklist {
			ids = append(ids, key.ID(p.Source))
		}
		slices.Sort(ids)
		if !slices.Equal(ids, p.Scope.Coverage.Expected) {
			return false
		}
	}
	return true
}

// MatchesConfig checks the semantic settings that live capture normally
// rechecks by rebuilding the plan. Credentials and batch sizes are local.
func (p Plan) MatchesConfig(c config.Config) bool {
	if p.Scope == nil || !Supports(p.Source.Kind, p.Target.Kind) || !p.MatchesSourceScope(c.Source) ||
		c.Target.Kind != p.Target.Kind || c.Target.Namespace != p.Target.Namespace ||
		c.Verification != p.Verification || c.Limits.ChunkTargetRows != p.Chunking.TargetRows ||
		p.FormatVersion >= BudgetVersion && c.Limits.ChunkMaxBytes != p.Chunking.MaxBytes ||
		!slices.Equal(c.Target.SchemaMappings, p.Scope.Schemas) {
		return false
	}
	a, err := artifact.Hash(c.Policy)
	b, e := artifact.Hash(p.Policy)
	return err == nil && e == nil && a == b
}
