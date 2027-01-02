package plan

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

const viewRules = "sqlserver_dm8_view_v1"

// ViewPlan describes source parsing separately from the selected translation.
// Compilation is a live observation, never a conclusion of the planner.
type ViewPlan struct {
	ID             string                 `json:"view_id"`
	Grammar        string                 `json:"grammar"`
	Rules          string                 `json:"rules"`
	Parsed         bool                   `json:"source_parsed"`
	Bound          bool                   `json:"references_bound"`
	Supported      bool                   `json:"semantics_supported"`
	SourceFailure  *sqlsyntax.ViewProblem `json:"source_failure,omitempty"`
	Failure        *sqlsyntax.ViewProblem `json:"failure,omitempty"`
	Actions        []string               `json:"actions,omitempty"`
	OverrideSHA256 string                 `json:"override_sha256,omitempty"`
	Dependencies   []string               `json:"dependencies,omitempty"`
	Columns        []config.ViewColumn    `json:"columns,omitempty"`
	StatementBytes int64                  `json:"statement_bytes,omitempty"`
	SelectHash     string                 `json:"select_sha256,omitempty"`
}

func (v *ViewPlan) block(problem *sqlsyntax.ViewProblem, reviewable bool) {
	v.Supported = false
	v.Failure = problem
	v.Actions = []string{"correct_source", "approve_exclusion"}
	if reviewable {
		v.Actions = append(v.Actions, "reviewed_override")
	}
}

func (c Contract) viewInputs(entries []Entry) (map[string]*Entry, map[string]config.ViewOverride) {
	byID := make(map[string]*Entry, len(entries))
	for i := range entries {
		byID[entries[i].StableID] = &entries[i]
	}
	reviews := map[string]config.ViewOverride{}
	for _, o := range c.Policy.ViewOverrides {
		reviews[o.Approval.ID] = o
	}
	return byID, reviews
}

// Edges come from the source catalog, including for a manual rewrite.
// Kahn's algorithm makes the approved creation order independent of discovery.
func (c Contract) planViews(entries []Entry) ([]string, bool) {
	byID, reviews := c.viewInputs(entries)
	pending := map[string]int{}
	children := map[string][]string{}
	var ready, order []string
	used := 0
	for i := range entries {
		o := &entries[i]
		if o.Kind != "view" || o.Decision == Excluded {
			continue
		}
		review, ok := reviews[o.StableID]
		if ok {
			used++
		}
		v, _ := c.compileView(o, byID, review, nil)
		o.Conversion = v
		if v.Failure != nil {
			o.refuse("view_" + strings.TrimPrefix(v.Failure.Reason, "view_"))
			continue
		}
		pending[o.StableID] = 0
		for _, id := range v.Dependencies {
			if byID[id].Kind == "view" {
				pending[o.StableID]++
				children[id] = append(children[id], o.StableID)
			}
		}
		if pending[o.StableID] == 0 {
			ready = append(ready, o.StableID)
		}
	}
	for len(ready) > 0 {
		slices.Sort(ready)
		var next []string
		for _, id := range ready {
			order = append(order, id)
			delete(pending, id)
			for _, child := range children[id] {
				pending[child]--
				if pending[child] == 0 {
					next = append(next, child)
				}
			}
		}
		ready = next
	}
	for id := range pending {
		o := byID[id]
		o.Conversion.block(o.View.Problem(sqlsyntax.Span{}, "FROM", "cycle_or_blocked_dependency"), false)
		o.refuse("view_cycle_or_blocked_dependency")
	}
	return order, used == len(c.Policy.ViewOverrides)
}

func (c Contract) compileView(o *Entry, byID map[string]*Entry, review config.ViewOverride, names map[string]string) (*ViewPlan, string) {
	v := &ViewPlan{ID: o.StableID, Grammar: sqlsyntax.Grammar, Rules: viewRules}
	pg := c.postgresStructure()
	if pg || KingbaseStructure(c.Rules) || IsOceanBase(c.Rules) {
		v.Rules = c.Rules
	}
	var def sqlsyntax.ViewDefinition
	if o.View != nil {
		def = *o.View
	}
	reject := func(reason string) (*ViewPlan, string) {
		v.block(def.Problem(sqlsyntax.Span{}, "VIEW", reason), false)
		return v, ""
	}
	if c.FormatVersion == PrereqVersion && def.Grammar == sqlsyntax.CallGrammar {
		v.Grammar = def.Grammar
	}
	if o.View == nil || o.DefinitionDigest == "" || def.Grammar != v.Grammar || c.Policy.Views != sqlsyntax.Grammar || len(o.Columns) == 0 || o.Names == nil || len(o.Names.Columns) != len(o.Columns) {
		return reject("definition_unavailable")
	}
	v.Parsed = def.Failure == nil
	v.SourceFailure = def.Failure
	if slices.Contains(o.Features, "secondary_index") || len(o.PrimaryKey) > 0 {
		return reject("indexed_view")
	}
	if len(c.dataFeatures(*o)) > 0 {
		return reject("unsupported_view_feature")
	}
	for _, b := range o.Bindings {
		dep := byID[b.ObjectID]
		if b.Status == prerequisite && dep != nil && dep.Kind == scalarFunction && c.Prerequisites != nil && v.Grammar == sqlsyntax.CallGrammar {
			v.Dependencies = append(v.Dependencies, b.ObjectID)
			continue
		}
		if b.Status != "mapped" || dep == nil || b.Kind != "expression" || dep.Kind != "table" && dep.Kind != "view" || dep.Decision == Excluded || dep.Names == nil || len(dep.Names.Columns) != len(dep.Columns) {
			return reject("unsafe_dependency")
		}
		if pg && (len(dep.Hierarchy) > 0 || slices.Contains(dep.Features, "partition_root")) {
			return reject("flattened_relation_semantics")
		}
		if slices.ContainsFunc(c.Policy.Transformations, func(t config.Transformation) bool { return t.TableID == dep.StableID }) {
			return reject("transformed_dependency")
		}
		v.Dependencies = append(v.Dependencies, b.ObjectID)
	}
	slices.Sort(v.Dependencies)
	v.Dependencies = slices.Compact(v.Dependencies)
	for i, col := range o.Columns {
		m := mapping(col)
		if IsOceanBase(c.Rules) {
			m = oceanMapping(col, c.Rules)
		} else if c.Rules == PostgresDM8Rules {
			m = postgresDMMapping(col)
		} else if IsKingbase(c.Rules) {
			m = kingbaseMapping(col, c.Rules)
		}
		if m.Decision == Blocked || !viewType(col) || pg && (len(col.Features) > 0 || col.Generated != nil) {
			return reject("output_type")
		}
		typ := m.Target
		if col.Type == "tinyint" && !IsOceanBase(c.Rules) {
			typ = "SMALLINT"
		}
		v.Columns = append(v.Columns, config.ViewColumn{Name: o.Names.Columns[i].Name, Type: typ})
	}
	if def.Failure != nil {
		switch def.Failure.Reason {
		case "cte", "set_operation", "pagination", "ordering", "subquery", "set_quantifier", "window", "join_type", "operator", "literal_requires_review", "apply", "unexpected_token":
		default:
			v.block(def.Failure, false)
			return v, ""
		}
	}
	manual := review.Approval.ID != ""
	dialect := sqlsyntax.SQLServer
	if pg {
		dialect = sqlsyntax.PostgreSQL
	}
	if manual {
		if v.Grammar == sqlsyntax.CallGrammar {
			return reject("override_function_dependency")
		}
		a := review.Approval
		if !review.Valid() || a.ID != o.StableID || a.SourceDigest != o.DefinitionDigest || a.Target != o.TargetName || !slices.Equal(a.Dependencies, v.Dependencies) || !slices.Equal(a.Columns, v.Columns) {
			return reject("override_contract")
		}
		v.OverrideSHA256 = review.SHA256
		def = review.Definition
		dialect = sqlsyntax.PostgreSQL
	} else if def.Failure != nil {
		v.block(def.Failure, true)
		return v, ""
	}
	q := def.Query(dialect)
	if q == nil {
		return reject("invalid_tokens")
	}
	b := viewBinder{contract: c, def: def, manual: manual, namespace: c.Target.Namespace, names: names, output: o, byID: byID, plan: v}
	if c.Scope != nil {
		b.fold = !pg && !manual && strings.Contains(c.Scope.Environment.Collation, "_CI_")
	}
	sql := b.compile(q)
	if b.failure != nil {
		v.block(b.failure, !manual)
		return v, ""
	}
	v.Supported = true
	stmt := viewDDL(*o, sql)
	if IsOceanBase(c.Rules) {
		stmt, _ = o.OceanBaseViewDDL(sql, "")
	}
	v.StatementBytes = int64(len(stmt))
	v.SelectHash = artifact.SHA256([]byte(sql))
	return v, sql
}

// Views follows the dependency order. Blocked/excluded views can never
// participate in execution, even if a caller is showing a draft.
func (c Contract) Views() []Entry {
	if len(c.ViewOrder) == 0 {
		return nil
	}
	byID, _ := c.viewInputs(c.Objects)
	var result []Entry
	for _, id := range c.ViewOrder {
		if o := byID[id]; o != nil && o.Conversion != nil && o.Conversion.Supported && (o.Decision == Auto || o.Decision == Unverified) {
			result = append(result, *o)
		}
	}
	return result
}

func (o Entry) ViewColumns() string {
	var cols []string
	for _, col := range o.Names.Columns {
		cols = append(cols, quote(col.Name))
	}
	return "(" + strings.Join(cols, ", ") + ")"
}

// ViewSelect rebinds the approved tree. Only the compiler chooses SQL syntax.
// Preflight may redirect relations to quoted staging or CTE names.
func (c Contract) ViewSelect(o Entry, names map[string]string) (string, error) {
	byID, reviews := c.viewInputs(c.Objects)
	if o.Conversion == nil || !o.Conversion.Supported || o.TargetName != quote(c.Target.Namespace)+"."+quote(o.PhysicalName()) {
		return "", artifact.ErrInvalid
	}
	v, query := c.compileView(&o, byID, reviews[o.StableID], nil)
	if !v.Supported || v.SelectHash != o.Conversion.SelectHash {
		return "", artifact.ErrInvalid
	}
	if len(names) > 0 {
		v, query = c.compileView(&o, byID, reviews[o.StableID], names)
		if !v.Supported {
			return "", artifact.ErrInvalid
		}
	}
	return query, nil
}

func (c Contract) CreateView(o Entry) (string, error) {
	query, err := c.ViewSelect(o, nil)
	if err != nil {
		return "", err
	}
	return viewDDL(o, query), nil
}

func viewDDL(o Entry, query string) string {
	return "CREATE VIEW " + o.TargetName + " " + o.ViewColumns() + " AS " + query + ";\n"
}

func (c Contract) appendViews(ddl *strings.Builder, omit map[string]bool) error {
	if len(c.ViewOrder) == 0 {
		return nil
	}
	byID, _ := c.viewInputs(c.Objects)
	available := map[string]bool{}
	if c.Prerequisites != nil {
		for _, u := range c.Prerequisites.Units {
			available[u.StableID] = true
		}
	}
	for _, o := range c.Tables() {
		available[o.StableID] = (o.Decision == Auto || o.Decision == Unverified) && !omit[o.PhysicalName()]
	}
	for _, o := range c.Views() {
		if slices.ContainsFunc(o.Conversion.Dependencies, func(id string) bool { return byID[id] == nil || !available[id] }) {
			if c.Executable {
				return artifact.ErrInvalid
			}
			continue
		}
		sql, err := c.CreateView(o)
		if err != nil {
			return err
		}
		ddl.WriteString(sql)
		available[o.StableID] = true
	}
	return nil
}
