// Package progctx builds the bounded context that an agent gets for one
// object: planned names, target types, callable routines and what the target
// was measured to support. It contains no connection data and no row values.
package progctx

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/secretscan"
	"github.com/whynpc9/dbark/internal/prog/triage"
)

const (
	FormatVersion = 5
	// MaxBytes keeps the context readable for a model in one piece.
	MaxBytes = 256 << 10
)

var ErrTooLarge = errors.New("the context exceeds its size limit")

// Argument is a parameter, return value or column with both types.
type Argument struct {
	Source     string   `json:"source_name"`
	Name       string   `json:"name"`
	SourceType string   `json:"source_type"`
	Type       string   `json:"target_type"`
	Mode       string   `json:"mode,omitempty"`
	HasDefault bool     `json:"has_default,omitempty"`
	Nullable   bool     `json:"nullable"`
	Behavior   []string `json:"behavior_changes,omitempty"`
}

type Signature struct {
	Parameters []Argument `json:"parameters"`
	Returns    *Argument  `json:"returns,omitempty"`
	Columns    []Argument `json:"result_columns,omitempty"`
}

// Target is the one object that target.sql may create. Name is exact.
// Quoted is how to write it. Header is a correct first line for it.
type Target struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Quoted string `json:"quoted"`
	Header string `json:"header,omitempty"`
	Signature
}

type Relation struct {
	StableID   string     `json:"stable_id"`
	Source     string     `json:"source_name"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name"`
	Quoted     string     `json:"quoted"`
	Uses       []string   `json:"uses"`
	PrimaryKey []string   `json:"primary_key"`
	Columns    []Argument `json:"columns"`
}

type Routine struct {
	StableID string `json:"stable_id"`
	Source   string `json:"source_name"`
	Target
}

// Platform summarizes the capability profile.
type Platform struct {
	Kind           string            `json:"kind"`
	ProductVersion string            `json:"product_version"`
	Mode           string            `json:"mode"`
	CaseSensitive  bool              `json:"case_sensitive_names"`
	Capabilities   map[string]string `json:"capabilities"`
	Functions      []string          `json:"allowed_functions"`
}

type SourceInfo struct {
	Dialect     string                 `json:"dialect"`
	Name        string                 `json:"qualified_name"`
	Session     *inventory.Session     `json:"session,omitempty"`
	Security    *inventory.Security    `json:"security,omitempty"`
	Volatility  *inventory.Volatility  `json:"volatility,omitempty"`
	Environment inventory.Environment  `json:"environment"`
	Features    []string               `json:"features"`
	Trigger     *inventory.TriggerInfo `json:"trigger,omitempty"`
}

// FixturePolicy tells the agent and downstream review bundles whether the
// workspace uses synthetic fixtures only or approved encrypted real samples.
// Business values never appear here.
type FixturePolicy struct {
	Mode                string                 `json:"mode"`
	Sensitive           bool                   `json:"sensitive"`
	RealSamplesApproved bool                   `json:"real_samples_approved"`
	ApprovalHash        string                 `json:"approval_hash,omitempty"`
	EncryptedFile       string                 `json:"encrypted_file,omitempty"`
	Tables              []samples.TableSummary `json:"tables,omitempty"`
	Notice              string                 `json:"notice"`
}

type Context struct {
	CatalogVersion int               `json:"catalog_version"`
	FormatVersion  int               `json:"format_version"`
	StableID       string            `json:"stable_id"`
	ObjectDigest   string            `json:"object_digest"`
	PlanHash       string            `json:"plan_hash"`
	ProfileID      string            `json:"profile_id"`
	LintRules      string            `json:"lint_rules"`
	Verdict        triage.Verdict    `json:"verdict"`
	Reasons        []string          `json:"verdict_reasons"`
	SecretScan     secretscan.Report `json:"secret_scan"`
	Fixtures       FixturePolicy     `json:"fixtures"`
	Source         SourceInfo        `json:"source"`
	Target         Target            `json:"target"`
	Relations      []Relation        `json:"relations"`
	Routines       []Routine         `json:"routines"`
	Platform       Platform          `json:"platform"`
	// Blockers stop lint and compile. Each names what the plan, the target
	// types or this version of dbark cannot provide.
	Blockers []Blocker `json:"blockers"`
}

type Blocker struct {
	Reason string `json:"reason"`
	Name   string `json:"name,omitempty"`
}

type Input struct {
	Object         inventory.Object
	Verdict        triage.Item
	Inventory      inventory.Inventory
	Plan           plan.Plan
	Profile        profile.Report
	SourceText     string
	SampleApproval *samples.Approval
	// Dialect rules come from the target's lint package.
	LintRules string
	Functions []string
	Header    func(Target) string
}

// SandboxDependency selects the edges used both to build the context and
// to bind a test to the objects it can reach. SQL Server alias types use
// their base types and have no object of their own in the sandbox.
func SandboxDependency(owner string, d inventory.Dependency) bool {
	return d.StableID != "" && d.StableID != owner && d.Kind != "user_type"
}

// Build resolves every name through the plan and never invents one. What it
// cannot resolve becomes a blocker instead of a guess.
func Build(in Input) (Context, error) {
	digest, err := in.Object.Digest()
	if err != nil {
		return Context{}, err
	}
	o := in.Object
	quotedOff := o.Session != nil && !o.Session.QuotedIdentifier
	scan := secretscan.Scan(in.SourceText, secretscan.Options{
		Dialect:             in.Inventory.Source.Kind,
		QuotedIdentifierOff: quotedOff,
	})
	fixtures := FixturePolicy{
		Mode:   samples.ModeSynthetic,
		Notice: samples.DefaultNotice,
	}
	if in.SampleApproval != nil {
		ap := *in.SampleApproval
		if ap.Verify() != nil || ap.StableID != o.StableID || ap.ObjectDigest != digest || ap.PlanHash != in.Plan.PlanHash {
			return Context{}, artifact.ErrInvalid
		}
		fixtures = FixturePolicy{
			Mode:                samples.ModeRealApproved,
			Sensitive:           true,
			RealSamplesApproved: true,
			ApprovalHash:        ap.ApprovalHash,
			EncryptedFile:       samples.File,
			Tables:              slices.Clone(ap.Tables),
			Notice:              samples.SensitiveNotice,
		}
	}
	c := Context{FormatVersion: FormatVersion, CatalogVersion: disposition.CatalogVersion, StableID: o.StableID, ObjectDigest: digest, PlanHash: in.Plan.PlanHash, ProfileID: in.Profile.Profile.ID,
		LintRules: in.LintRules, Verdict: in.Verdict.Verdict, Reasons: in.Verdict.Reasons,
		SecretScan: scan, Fixtures: fixtures,
		Source: SourceInfo{Dialect: in.Inventory.Source.Kind, Name: o.QualifiedName, Session: o.Session, Security: o.Security, Volatility: o.Volatility,
			Environment: in.Inventory.Environment, Features: o.Fingerprint.Features, Trigger: o.Trigger},
		Relations: []Relation{}, Routines: []Routine{}, Blockers: []Blocker{}}
	env := in.Profile.Profile.Environment
	c.Platform = Platform{Kind: in.Plan.Target.Kind, ProductVersion: env.ProductVersion, Mode: env.Mode,
		CaseSensitive: env.Settings["case_sensitive"] != "0", Capabilities: map[string]string{}, Functions: in.Functions}
	for _, key := range profile.ProgramItems {
		c.Platform.Capabilities[key] = string(in.Profile.Profile.Capabilities[key].State)
	}
	for _, r := range in.Profile.ProgramRestrictions() {
		c.block("profile_restricted", r)
	}
	if o.Kind == inventory.Procedure && in.Plan.Target.Kind == "dm8" {
		// The completion projection follows every native result set, even
		// for a procedure whose source returns only one. The witness assumes
		// the measured semantics of caller transactions on this exact build.
		required := []string{"prog_language", "prog_commit_in_procedure", "prog_exception_model", "prog_multiple_result_sets", "prog_object_recheck", "prog_object_status"}
		if sig := o.Signature; sig != nil {
			inout, defaults := false, false
			for _, p := range sig.Parameters {
				inout = inout || p.Mode == "inout"
				defaults = defaults || p.HasDefault
			}
			if inout {
				required = append(required, "prog_procedure_inout_parameters")
			}
			if defaults {
				required = append(required, "prog_default_parameters")
			}
		}
		for _, key := range required {
			if !in.Profile.Tested(key) {
				c.block("procedure_capability_not_proven", key)
			}
		}
	}
	for _, r := range in.Plan.Blockers {
		if strings.Contains(r, "mapping") || strings.Contains(r, "prefix") {
			c.block("plan_names_not_final", r)
		}
	}
	c.Target = c.routine(in, o)
	if in.Header != nil {
		c.Target.Header = in.Header(c.Target)
	}
	for _, d := range in.Inventory.RuntimeDependencies(o) {
		if !SandboxDependency(o.StableID, d) {
			continue
		}
		if callee, ok := in.Inventory.Find(d.StableID); ok {
			if callee.Kind == inventory.Synonym {
				c.block("synonym_not_supported", callee.QualifiedName)
				continue
			}
			c.Routines = append(c.Routines, Routine{StableID: d.StableID, Source: callee.QualifiedName, Target: c.routine(in, callee)})
			continue
		}
		if o.Kind == inventory.Trigger && o.Trigger != nil && d.Kind == "view" && d.StableID == o.Trigger.TableID {
			continue // add the planned view after every physical table
		}
		c.relation(in, d)
	}
	if o.Kind == inventory.Trigger {
		c.trigger(in)
	}
	if c.Target.Name != "" {
		for _, e := range in.Plan.Objects {
			if e.StableID != o.StableID && e.Rule == nil && e.Kind != "index" && strings.EqualFold(e.PhysicalName(), c.Target.Name) {
				c.block("target_name_collision", catalog.QuoteSQLServer(e.Schema)+"."+catalog.QuoteSQLServer(e.Name))
			}
		}
	}
	slices.SortFunc(c.Blockers, func(a, b Blocker) int { return strings.Compare(a.Reason+"\x00"+a.Name, b.Reason+"\x00"+b.Name) })
	c.Blockers = slices.Compact(c.Blockers)
	return c, nil
}

func (c *Context) block(reason, name string) { c.Blockers = append(c.Blockers, Blocker{reason, name}) }

func entry(p plan.Plan, id string) (plan.Entry, bool) {
	i := slices.IndexFunc(p.Objects, func(e plan.Entry) bool { return e.StableID == id })
	if i < 0 {
		return plan.Entry{}, false
	}
	return p.Objects[i], true
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// routine plans the target side of a procedure or function. The migration
// plan cannot create it, but it has already reserved its name.
func (c *Context) routine(in Input, o inventory.Object) Target {
	t := Target{Kind: o.Kind, Signature: Signature{Parameters: []Argument{}}}
	e, ok := entry(in.Plan, o.StableID)
	if !ok || e.Names == nil || slices.Contains(e.Reasons, "target_identifier") || slices.Contains(e.Reasons, "name_collision") {
		c.block("name_not_planned", o.QualifiedName)
		return t
	}
	t.Name, t.Quoted = e.PhysicalName(), quote(e.PhysicalName())
	if o.Signature == nil {
		return t
	}
	seen := map[string]bool{}
	convert := func(p inventory.Parameter) Argument {
		a := Argument{Source: p.Name, Name: strings.ToUpper(strings.TrimPrefix(p.Name, "@")), SourceType: describe(p), Mode: p.Mode, HasDefault: p.HasDefault, Nullable: p.Nullable}
		typed, ok := in.Plan.RoutineType(p.Column())
		if !ok || p.TableType {
			c.block("type_not_mapped", o.QualifiedName+" "+p.Name)
			return a
		}
		a.Type, a.Behavior = typed.Target, typed.Behavior
		return a
	}
	for _, p := range o.Signature.Parameters {
		a := convert(p)
		if seen[a.Name] || a.Name == "" || len(a.Name) > 128 {
			c.block("parameter_name", o.QualifiedName+" "+p.Name)
		}
		seen[a.Name] = true
		t.Parameters = append(t.Parameters, a)
	}
	if o.Signature.Returns != nil {
		a := convert(*o.Signature.Returns)
		t.Returns = &a
	}
	for _, p := range o.Signature.Columns {
		a := convert(p)
		a.Name = p.Name
		t.Columns = append(t.Columns, a)
	}
	return t
}

func describe(p inventory.Parameter) string {
	out := declared(p.Column())
	if p.UserType != "" {
		out = p.UserType + " (" + out + ")"
	}
	return out
}

func (c *Context) relation(in Input, d inventory.Dependency) {
	source := catalog.QuoteSQLServer(d.Schema) + "." + catalog.QuoteSQLServer(d.Name)
	if d.Kind != "table" {
		// A view needs its own sandbox copy and a sequence its position.
		c.block("dependency_kind_not_supported", source)
		return
	}
	e, ok := entry(in.Plan, d.StableID)
	types, typed := e.ColumnTypes()
	if !ok || !typed || e.Names == nil || e.Decision != plan.Auto || len(e.Names.Columns) != len(e.Columns) {
		c.block("table_not_approved", source)
		return
	}
	r := Relation{StableID: d.StableID, Source: source, Kind: d.Kind, Name: e.PhysicalName(), Quoted: quote(e.PhysicalName()),
		Uses: d.Uses, PrimaryKey: e.Physical().PrimaryKey, Columns: []Argument{}}
	if r.PrimaryKey == nil {
		r.PrimaryKey = []string{}
	}
	for i, col := range e.Columns {
		r.Columns = append(r.Columns, Argument{Source: col.Name, Name: e.Names.Columns[i].Name, SourceType: declared(col), Type: types[i],
			Nullable: col.Nullable, Behavior: e.Mappings[i].Behavior})
	}
	c.Relations = append(c.Relations, r)
}

// Encode is the exact content of context.json.
func (c Context) Encode() ([]byte, error) {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(data) >= MaxBytes {
		return nil, ErrTooLarge
	}
	return append(data, '\n'), nil
}

func Decode(data []byte) (Context, error) {
	var c Context
	if artifact.Decode(data, &c) != nil || c.FormatVersion != FormatVersion || c.CatalogVersion != disposition.CatalogVersion {
		return Context{}, artifact.ErrInvalid
	}
	return c, nil
}

// declared renders a SQL Server type as its definition would write it.
func declared(c catalog.Column) string {
	length := func(n int) string {
		if n < 0 {
			return "(max)"
		}
		return fmt.Sprintf("(%d)", n)
	}
	switch c.Type {
	case "char", "varchar", "binary", "varbinary":
		return c.Type + length(c.MaxBytes)
	case "nchar", "nvarchar":
		if c.MaxBytes < 0 {
			return c.Type + length(-1)
		}
		return c.Type + length(c.MaxBytes/2)
	case "decimal", "numeric":
		return fmt.Sprintf("%s(%d,%d)", c.Type, c.Precision, c.Scale)
	case "time", "datetime2", "datetimeoffset":
		return c.Type + length(c.Scale)
	}
	return c.Type
}
