package plan

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/structure"
)

const structureRules = "sqlserver_dm8_integer_structure_v1"

// Layout holds only physical identifiers and typed target semantics. The
// original declarations and dependencies stay on their inventory entries.
type Layout struct {
	Rules   string `json:"rules"`
	Items   []Item `json:"items,omitempty"`
	Pending bool   `json:"member_approval_pending,omitempty"`
}

// HasCalls selects the extended grammar only when a physical table was
// planned with a bound function. Legacy table inspection stays unchanged.
func (l *Layout) HasCalls() bool {
	return l != nil && slices.ContainsFunc(l.Items, func(i Item) bool {
		return len(i.Rule.Expression.Calls()) > 0
	})
}

type Item struct {
	ID     string         `json:"object_id"`
	Column int            `json:"column_ordinal,omitempty"`
	Name   string         `json:"name,omitempty"`
	Rule   structure.Rule `json:"rule"`
}

type StructureChange struct {
	ObjectID string `json:"object_id"`
	Column   int    `json:"column_ordinal,omitempty"`
	Action   string `json:"action"`
	Impact   string `json:"impact"`
	Approval
}

func (o Entry) structurePending() bool {
	return o.Layout != nil && o.Layout.Pending || slices.ContainsFunc(o.Changes, func(c StructureChange) bool { return !c.Approved })
}

func (o Entry) Writable(ordinal int) bool {
	return o.Layout == nil || !slices.ContainsFunc(o.Layout.Items, func(it Item) bool {
		return it.Column == ordinal && it.Rule.Kind == structure.Generated
	})
}

type structurePlanner struct {
	contract  Contract
	functions map[string]string
	tables    map[[2]string]*Entry
	sequences map[string]*Entry
	requests  map[slot]config.StructureApproval
}

func (p *structurePlanner) change(o *Entry, column int, action, impact string, target structure.Rule) {
	k := slot{o.StableID, column}
	r := p.requests[k]
	c := StructureChange{ObjectID: o.StableID, Column: column, Action: action, Impact: impact}
	if r.Action == action {
		delete(p.requests, k)
		c.Ref = r.Ref
		rules := structureRules
		if IsKingbaseTyped(p.contract.Rules) || p.contract.Rules == PostgresDM8Rules || IsOceanBase(p.contract.Rules) {
			rules = p.contract.Rules
		}
		c.Hash, _ = artifact.Hash(struct {
			Rules, Inventory, Source, Namespace, Name, Profile, Environment string
			Target                                                          structure.Rule
			Change                                                          StructureChange
		}{rules, p.contract.InventoryHash, o.Fingerprint, p.contract.Target.Namespace, o.TargetName,
			p.contract.Target.ProfileID, p.contract.Target.EnvironmentFingerprint, target, c})
		c.Approved = c.Hash == r.Hash
	}
	o.Changes = append(o.Changes, c)
}

func (c Contract) structures(entries []Entry) bool {
	if PostgresTypes(c.Rules) {
		return c.postgresChanges(entries)
	}
	if c.Rules == KingbaseRules {
		return true
	}
	return c.planStructures(entries)
}

// Keys must be decided before references, independent of catalog row order.
// An unhandled child may never disappear by stripping a generic table flag.
func (c Contract) planStructures(entries []Entry) bool {
	p := structurePlanner{contract: c, tables: map[[2]string]*Entry{}, requests: map[slot]config.StructureApproval{}}
	for _, a := range c.Policy.StructureApprovals {
		p.requests[slot{a.ObjectID, a.Column}] = a
	}
	p.layouts(entries)
	return len(p.requests) == 0
}

func (p *structurePlanner) layouts(entries []Entry) {
	c := p.contract
	if c.FormatVersion == PrereqVersion {
		p.functions = map[string]string{}
		for _, o := range entries {
			if o.Kind == scalarFunction && o.Decision == Excluded {
				p.functions[o.StableID] = o.PhysicalName()
			}
		}
	}
	pg := c.postgresStructure()
	if !IsKingbase(c.Rules) && !IsOceanBase(c.Rules) {
		rejectDuplicateIndexes(entries)
	}
	for i := range entries {
		o := &entries[i]
		if o.Kind != "table" || o.Decision == Excluded {
			continue
		}
		p.tables[[2]string{o.Schema, o.Name}] = o
		o.Layout = &Layout{Rules: structureRules}
		if pg || KingbaseStructure(c.Rules) || IsOceanBase(c.Rules) {
			o.Layout.Rules = c.Rules
		}
		for j, col := range o.Columns {
			if col.Generated != nil {
				if KingbaseStructure(c.Rules) || IsOceanBase(c.Rules) {
					p.pgGenerated(o, col)
				} else {
					p.generated(o, j)
				}
			}
		}
		if pg {
			p.pgPrimary(o)
			continue
		}
		if !IsKingbase(c.Rules) && !IsOceanBase(c.Rules) && c.FormatVersion >= DirectVersion && len(o.PrimaryKey) == 0 && o.PrimaryIndex == nil && c.Policy.NoStableKey == "table_generation" {
			o.Direct = &Direct{Strategy: "table_generation", OnInterruption: "restart_whole_table", Publication: "full_verify_then_rename"}
		}
		o.Spool = c.FormatVersion >= PackageVersion && len(o.PrimaryKey) == 0 && o.PrimaryIndex == nil && c.Policy.NoStableKey == "table_spool"
		if d := o.PrimaryIndex; d != nil && (d.Kind != structure.Primary || !d.Unique || d.Disabled || d.Rejected != "" ||
			d.IgnoreDuplicate || d.Filter || len(d.Include) > 0 || len(o.PrimaryKey) != 1 || len(d.Keys) != 1 ||
			d.Keys[0].Descending || d.Keys[0].Name != o.PrimaryKey[0] || d.Method != "CLUSTERED" && d.Method != "NONCLUSTERED") {
			o.refuse("nonstandard_primary_key")
		}
	}
	if IsOceanBase(c.Rules) {
		for i := range entries {
			if o := &entries[i]; o.Decision != Excluded && (o.Kind == "sequence" || o.HasGenerator() || slices.ContainsFunc(o.Columns, func(c catalog.Column) bool { return slices.Contains(c.Features, "identity") })) {
				o.refuse("generator_continuation_unverified")
			}
		}
	} else if pg {
		p.pgSequences(entries)
	} else if c.FormatVersion >= GeneratorVersion {
		p.generators(entries)
	}
	for _, foreign := range []bool{false, true} {
		for i := range entries {
			o := &entries[i]
			if o.Parent == "" && o.Rule != nil && pg && o.Decision != Excluded {
				o.refuse("parent_table_required")
			}
			if o.Parent == "" || (o.Kind == structure.Foreign) != foreign {
				continue
			}
			t := p.tables[[2]string{o.Schema, o.Parent}]
			if t == nil {
				if o.Decision != Excluded && o.Rule != nil {
					o.refuse("parent_table_required")
				}
				continue
			}
			if o.Kind == "sql_trigger" && c.TriggerDeferred(o.StableID, t.StableID) {
				continue
			}
			if o.Decision == Excluded || o.Rule == nil || o.Rule.Kind != o.Kind {
				t.refuse("unsupported_or_excluded_member")
				continue
			}
			target := p.member(o, t)
			if len(o.Reasons) > 0 {
				t.refuse("unsupported_member")
				continue
			}
			if o.structurePending() || o.Exclusion != nil {
				t.Layout.Pending = true
			}
			t.Layout.Items = append(t.Layout.Items, Item{ID: o.StableID, Name: o.PhysicalName(), Rule: target})
		}
	}
	for _, t := range p.tables {
		slices.SortFunc(t.Layout.Items, func(a, b Item) int {
			return cmp.Or(strings.Compare(a.ID, b.ID), cmp.Compare(a.Column, b.Column))
		})
	}
}

// DM8 -3236 applies to explicit indexes with the same ordered columns,
// directions and uniqueness. A constraint's implicit index is independent.
func rejectDuplicateIndexes(entries []Entry) {
	type signature struct {
		schema, table, keys string
		unique              bool
	}
	seen := map[signature]*Entry{}
	for i := range entries {
		o := &entries[i]
		if o.Decision == Excluded || o.Rule == nil || o.Kind != structure.Index {
			continue
		}
		d := o.Rule
		s := signature{o.Schema, o.Parent, structure.KeySQL(d.Keys), d.Unique}
		if prev := seen[s]; prev != nil {
			prev.refuse("duplicate_target_index")
			o.refuse("duplicate_target_index")
		}
		seen[s] = o
	}
}

func column(t *Entry, name string) (catalog.Column, string, bool) {
	for i, c := range t.Columns {
		if c.Name == name {
			return c, t.Names.Columns[i].Name, true
		}
	}
	return catalog.Column{}, "", false
}

func integerColumn(c catalog.Column) bool {
	switch c.Type {
	case "tinyint", "smallint", "int", "bigint":
		return c.Generated == nil
	}
	return false
}

func validInteger(c catalog.Column, n int64) bool {
	switch c.Type {
	case "tinyint":
		return n >= 0 && n <= math.MaxUint8
	case "smallint":
		return n >= math.MinInt16 && n <= math.MaxInt16
	case "int":
		return n >= math.MinInt32 && n <= math.MaxInt32
	case "bigint":
		return true
	}
	return false
}

// SQL Server infers decimal types for large literals. Bind arithmetic only
// in the measured INT subset, without implicit character or decimal casts.
func integerExpression(t *Entry, d structure.Rule) (*structure.Expr, bool) {
	return bindInteger(t, d, nil)
}

// A blocked draft can still propose an independent structure approval
// (e.g. virtualizing a persisted column). Its missing binding stays a
// blocker until an approved function with this signature is present.
func (p *structurePlanner) expression(t, caller *Entry, column int, d structure.Rule) (*structure.Expr, bool) {
	return bindInteger(t, d, func(f *structure.Expr) bool {
		c := p.contract
		u, ok := c.function(caller, column, f.Schema, f.Name, len(f.Args))
		if !ok && c.FormatVersion == PrereqVersion {
			id := c.scalarID(f.Schema, f.Name)
			edge := catalog.Dependency{Kind: "expression", ObjectID: id, SourceColumn: column}
			name, found := p.functions[id]
			if found && slices.ContainsFunc(caller.Bindings, func(b Binding) bool { return b.Dependency == edge && b.Status == "missing_prerequisite" }) {
				f.Schema, f.Name = c.Target.Namespace, name
				return true
			}
		}
		if !ok {
			return false
		}
		f.Schema, f.Name = c.Target.Namespace, u.Name
		return true
	})
}

func bindInteger(t *Entry, d structure.Rule, bind func(*structure.Expr) bool) (*structure.Expr, bool) {
	if d.Rejected != "" || d.Expression == nil {
		return nil, false
	}
	var safe func(*structure.Expr) bool
	safe = func(e *structure.Expr) bool {
		if e == nil || e.Op == "integer" && (e.Integer < -math.MaxInt32 || e.Integer > math.MaxInt32) {
			return false
		}
		for _, a := range e.Args {
			if !safe(a) {
				return false
			}
		}
		return true
	}
	if !safe(d.Expression) {
		return nil, false
	}
	e, ok := d.Expression.Bind(func(name string) (string, bool) {
		if d.Kind == structure.Default {
			return "", false
		}
		c, physical, found := column(t, name)
		return physical, found && c.Type == "int" && (c.Generated == nil || d.Kind == structure.Check)
	})
	if !ok {
		return nil, false
	}
	parse := structure.Parse
	for _, f := range e.Calls() {
		if bind == nil || !bind(f) {
			return nil, false
		}
		parse = structure.ParseCalls
	}
	// A decoded tree must still round-trip through the same expression
	// grammar. In particular a scalar cannot be supplied as a CHECK.
	sql, err := e.SQL()
	if err != nil {
		return nil, false
	}
	_, reason := parse(d.Kind, sql)
	return e, reason == ""
}

func (p *structurePlanner) generated(o *Entry, i int) {
	c := o.Columns[i]
	d := *c.Generated
	expr, ok := p.expression(o, o, c.Ordinal, d)
	if !ok || d.Kind != structure.Generated || d.Column != c.Name || !d.Deterministic || !d.Precise || c.Type != "int" ||
		slices.Contains(o.PrimaryKey, c.Name) {
		o.refuse(fmt.Sprintf("column_%d_unsupported_generation", c.Ordinal))
		return
	}
	dst := structure.Rule{Kind: structure.Generated, Column: o.Names.Columns[i].Name, Expression: expr}
	if p.requests[slot{o.StableID, c.Ordinal}].Action == "materialize" {
		p.change(o, c.Ordinal, "materialize", "stored_value_no_future_recomputation", structure.Rule{Column: dst.Column})
		return
	}
	if expr.Op == "column" {
		// DM8 rejects a bare column alias as a virtual expression. Adding
		// zero preserves both every INT and NULL without a wider type.
		dst.Expression = &structure.Expr{Op: "+", Args: []*structure.Expr{expr, {Op: "integer"}}}
	}
	if d.Persisted {
		p.change(o, c.Ordinal, "virtualize", "recompute_instead_of_persist", dst)
	}
	o.Layout.Items = append(o.Layout.Items, Item{ID: o.StableID, Column: c.Ordinal, Rule: dst})
}

func (p *structurePlanner) member(o, t *Entry) structure.Rule {
	d := *o.Rule
	if d.Rejected != "" {
		o.refuse("unsupported_definition_" + d.Rejected)
	}
	if d.NotForReplication || d.Deferrable || d.Deferred {
		o.refuse("unsupported_constraint_mode")
	}
	if (d.Disabled || d.Untrusted) && d.Kind != structure.Check && d.Kind != structure.Foreign {
		o.refuse("disabled_index")
	}
	switch d.Kind {
	case structure.Index, structure.Unique:
		if IsOceanBase(p.contract.Rules) {
			oceanIndex(o, t, d, p.contract.Rules)
		}
		if p.contract.postgresStructure() {
			return p.pgIndex(o, t, d)
		}
		return p.index(o, t, d)
	case structure.Default:
		c, name, ok := column(t, d.Column)
		if d.Sequence != nil {
			seq := p.sequences[o.StableID]
			if !ok || seq == nil {
				o.refuse("unverified_sequence_default")
				return d
			}
			if seq.structurePending() || seq.Exclusion != nil {
				t.Layout.Pending = true
			}
			d.Column = name
			d.Sequence = &structure.SequenceName{Schema: p.contract.Target.Namespace, Name: seq.PhysicalName()}
			return d
		}
		if ok && c.Type == "int" && c.Generated == nil && len(d.Expression.Calls()) > 0 {
			if expr, bound := p.expression(t, o, 0, d); bound {
				d.Expression, d.Column = expr, name
				return d
			}
		}
		if !ok || c.Generated != nil || d.Expression == nil || d.Expression.Op != "integer" || !validInteger(c, d.Expression.Integer) {
			o.refuse("unsupported_default")
		}
		d.Column = name
	case structure.Check:
		var ok bool
		d.Expression, ok = p.expression(t, o, 0, d)
		if !ok {
			o.refuse("unsupported_check")
		}
	case structure.Foreign:
		d = p.foreign(o, t, d)
	default:
		o.refuse("unsupported_member_kind")
	}
	if (d.Disabled || d.Untrusted) && (len(o.Reasons) == 0 || slices.Equal(o.Reasons, []string{"missing_prerequisite_dependency"})) {
		d.Disabled, d.Untrusted = false, false
		p.change(o, 0, "validate", "enable_and_validate_all_rows", d)
	}
	return d
}

func (p *structurePlanner) index(o, t *Entry, d structure.Rule) structure.Rule {
	if d.Filter {
		o.refuse("filtered_index")
	}
	if len(d.Include) > 0 {
		o.refuse("included_columns")
	}
	if d.Method != "NONCLUSTERED" || len(d.Keys) == 0 || len(d.Keys) > 16 || d.IgnoreDuplicate ||
		d.Kind == structure.Unique && !d.Unique || d.Unique && d.Nulls != structure.NotDistinct {
		o.refuse("unsupported_index_semantics")
	}
	d.Keys = slices.Clone(d.Keys)
	allNullable, nullable := true, false
	for i, k := range d.Keys {
		c, name, ok := column(t, k.Name)
		switch {
		case !ok:
			o.refuse("unresolved_index_column")
		case c.Generated != nil:
			o.refuse("expression_index")
		case c.Collation != "" || strings.Contains(c.Type, "char"):
			o.refuse("collation_case_accent_or_padding_unverified")
		case !integerColumn(c):
			o.refuse("index_comparison_unverified")
		}
		if d.Kind == structure.Unique && k.Descending {
			o.refuse("descending_unique_constraint")
		}
		d.Keys[i].Name = name
		allNullable = allNullable && c.Nullable
		nullable = nullable || c.Nullable
	}
	if KingbaseStructure(p.contract.Rules) || IsOceanBase(p.contract.Rules) {
		d.Method = "btree"
		if d.Unique {
			d.Nulls = structure.Distinct
			if nullable && len(o.Reasons) == 0 {
				p.change(o, 0, "accept_nulls", "duplicate_keys_with_any_null_component_allowed", d)
			}
		}
		return d
	}
	d.Method = "NORMAL"
	if d.Unique {
		d.Nulls = structure.AllNullDistinct
		if allNullable && len(o.Reasons) == 0 {
			p.change(o, 0, "accept_nulls", "duplicate_all_null_keys_allowed", d)
		}
	}
	return d
}

func (p *structurePlanner) foreign(o, t *Entry, d structure.Rule) structure.Rule {
	if d.Reference == nil || len(d.Keys) == 0 || len(d.Keys) != len(d.Reference.Columns) || d.Reference.Match != "SIMPLE" {
		o.refuse("invalid_foreign_key")
		return d
	}
	r := *d.Reference
	parent := p.tables[[2]string{r.Schema, r.Table}]
	if parent == nil {
		o.refuse("referenced_table_required")
		return d
	}
	for _, a := range []string{r.Delete, r.Update} {
		if a != "NO ACTION" && a != "CASCADE" && a != "SET NULL" {
			o.refuse("unsupported_referential_action")
		}
	}
	d.Keys = slices.Clone(d.Keys)
	r.Columns = slices.Clone(r.Columns)
	for i, k := range d.Keys {
		c, name, ok := column(t, k.Name)
		to, ref, found := column(parent, r.Columns[i])
		if !ok || !found || !integerColumn(c) || !integerColumn(to) || c.Type != to.Type || k.Descending ||
			!c.Nullable && (r.Delete == "SET NULL" || r.Update == "SET NULL") {
			o.refuse("unsupported_reference_column")
		}
		d.Keys[i].Name, r.Columns[i] = name, ref
	}
	valid := slices.Equal(r.Columns, parent.Physical().PrimaryKey)
	for _, it := range parent.Layout.Items {
		if (it.Rule.Kind == structure.Unique || (KingbaseStructure(p.contract.Rules) || IsOceanBase(p.contract.Rules)) && it.Rule.Kind == structure.Index && it.Rule.Unique) && slices.EqualFunc(it.Rule.Keys, r.Columns, func(k structure.Key, name string) bool { return k.Name == name }) {
			valid = true
		}
	}
	if !valid {
		o.refuse("referenced_unique_constraint_required")
	}
	r.Schema, r.Table = p.contract.Target.Namespace, parent.PhysicalName()
	d.Reference = &r
	return d
}
