package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// CompileVersion covers the report format and the meaning of a pass.
const CompileVersion = 3

// Physical is one object that the server lists in the sandbox namespace.
type Physical struct {
	Name  string
	Kind  string // table, view, function, procedure, trigger or a server-specific kind
	ID    int64
	Valid bool
}

// Argument is a parameter as the catalog reports it, with the type written
// like the plan writes it. The return value has position 0 and no name.
type Argument struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Mode string `json:"mode"`
}

// Dependency is a reference that the server bound for the stored object.
type Dependency struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// Readback is what the catalog says after CREATE returned.
type Readback struct {
	Exists       bool            `json:"exists"`
	Valid        bool            `json:"valid"`
	Returns      *Argument       `json:"returns,omitempty"`
	Arguments    []Argument      `json:"arguments"`
	Dependencies []Dependency    `json:"dependencies"`
	SourceStored bool            `json:"source_matches"`
	Trigger      *TriggerDetails `json:"trigger,omitempty"`
}

// Diagnostic is a server error about one object. Message can quote the SQL,
// so it belongs in the report file and never in ordinary output.
type Diagnostic struct {
	Code    string `json:"code"`
	Line    int    `json:"line"` // 0 if the server gave none
	Column  int    `json:"column"`
	Message string `json:"message"`
}

func (d *Diagnostic) Error() string { return "server error " + d.Code }

// Target is the adapter seam. Every method uses the sandbox account. SQL
// errors that concern the statement are returned as *Diagnostic. Any other
// error leaves the outcome unknown.
type Target interface {
	// Check compares the live server with the registration and repeats the
	// isolation check from inside the sandbox.
	Check(ctx context.Context, r Registration) error
	Objects(ctx context.Context) ([]Physical, error)
	CreateTable(ctx context.Context, ddl string) error
	// Create runs the agent's statement. Warned means that the server
	// stored an object with compilation errors.
	Create(ctx context.Context, sql string) (warned bool, err error)
	Drop(ctx context.Context, o Physical) error
	Readback(ctx context.Context, o Physical, sql string) (Readback, error)
	// Diagnose compiles a stored object again to learn what is wrong.
	Diagnose(ctx context.Context, o Physical) (*Diagnostic, error)
	Close() error
}

var (
	// ErrBreached is a proven way out of the sandbox.
	ErrBreached = errors.New("the sandbox account reached something outside its namespace")
	// ErrUnproven means that the isolation check could not be completed.
	ErrUnproven = errors.New("sandbox isolation could not be confirmed")
	// ErrForeign protects objects that prog did not create.
	ErrForeign = errors.New("the sandbox holds an object that this run did not register")
	// ErrDependency asks for the needed routine to be compiled first.
	ErrDependency = errors.New("a needed routine is not compiled in the sandbox")
	// ErrUnknown means that the server may or may not have applied a change.
	ErrUnknown = errors.New("the sandbox change has an unknown outcome. Run the command again")
)

// TableSpec is a table that the object reads, as the plan would create it.
type TableSpec struct {
	StableID, Name, DDL string
}

// RoutineSpec is a routine that the object calls, with the hash of the text
// that its own workspace proved to compile. Only Verify needs the rest.
type RoutineSpec struct {
	StableID, Name, SQLSHA256 string

	Context progctx.Context
	SQL     []byte
}

type Job struct {
	Context  progctx.Context
	File     string
	SQL      []byte
	Tables   []TableSpec
	Views    []ViewSpec
	Routines []RoutineSpec
}

// Report is the content of results/compile.json.
type Report struct {
	FormatVersion int              `json:"format_version"`
	Status        string           `json:"status"`
	StableID      string           `json:"stable_id"`
	Registration  string           `json:"registration_hash"`
	TargetSHA256  string           `json:"target_sha256"`
	Findings      []lint.Finding   `json:"findings"`
	Warned        bool             `json:"created_with_warning"`
	Readback      *Readback        `json:"readback,omitempty"`
	Diagnostics   []Diagnostic     `json:"server_diagnostics"`
	Inputs        workspace.Inputs `json:"inputs"`
}

func (r Report) Passed() bool { return r.Status == "compiled" }

// reconcile matches the registry with the server. Records without an object
// are dropped. An unconfirmed record adopts its object: the sandbox held no
// unregistered object when the record was written.
func (g *Registry) reconcile(ctx context.Context, t Target) (map[string]Physical, []Physical, error) {
	list, err := t.Objects(ctx)
	if err != nil {
		return nil, nil, err
	}
	live := map[string]Physical{}
	var foreign []Physical
	for _, p := range list {
		id := ""
		for _, o := range g.Objects {
			if o.Name == p.Name && o.Kind == p.Kind && (o.PhysicalID == p.ID || o.PhysicalID == 0) {
				id = o.StableID
			}
		}
		if id == "" {
			foreign = append(foreign, p)
			continue
		}
		live[id] = p
	}
	for id, o := range g.Objects {
		p, ok := live[id]
		if !ok {
			if err := g.forget(id); err != nil {
				return nil, nil, err
			}
		} else if o.PhysicalID == 0 {
			o.PhysicalID = p.ID
			if _, err := g.put(o); err != nil {
				return nil, nil, err
			}
		}
	}
	return live, foreign, nil
}

// Compile creates the object in the sandbox and judges it by what the
// catalog holds afterwards. A successful CREATE alone proves nothing.
func (g *Registry) Compile(ctx context.Context, t Target, j Job) (Report, error) {
	sum := artifact.SHA256(j.SQL)
	c := j.Context
	r := Report{FormatVersion: CompileVersion, Status: "compile_failed", StableID: c.StableID, Registration: g.Hash, TargetSHA256: sum,
		Findings: []lint.Finding{}, Diagnostics: []Diagnostic{}}
	if c.ProfileID != g.ProfileID || !g.validTables(j, false) {
		return r, artifact.ErrInvalid
	}
	if err := t.Check(ctx, g.Registration); err != nil {
		return r, err
	}
	live, foreign, err := g.reconcile(ctx, t)
	if err != nil {
		return r, err
	}
	if len(foreign) > 0 {
		return r, ErrForeign
	}
	for _, n := range j.Routines {
		p, ok := live[n.StableID]
		if o := g.Objects[n.StableID]; !ok || o.SQLSHA256 != n.SQLSHA256 || p.Name != n.Name {
			return r, ErrDependency
		}
		if !p.Valid {
			// A change below it invalidated the object. The server can
			// validate the unchanged text again.
			if d, err := t.Diagnose(ctx, p); err != nil {
				return r, err
			} else if d != nil {
				return r, ErrDependency
			}
		}
	}
	for _, spec := range j.Tables {
		if err := g.table(ctx, t, live, spec); err != nil {
			return r, err
		}
	}
	for i := range j.Views {
		v := &j.Views[i]
		if err := g.relation(ctx, t, live, v.TableSpec, v); err != nil {
			return r, err
		}
	}
	if p, ok := live[c.StableID]; ok {
		if err := g.drop(ctx, t, c.StableID, p); err != nil {
			return r, err
		}
	}
	kind := routineKind(c)
	record, err := g.put(Record{StableID: c.StableID, Kind: kind, Name: c.Target.Name, SQLSHA256: sum})
	if err != nil {
		return r, err
	}
	warned, err := t.Create(ctx, string(j.SQL))
	r.Warned = warned
	var refused *Diagnostic
	if err != nil && !errors.As(err, &refused) {
		return r, errors.Join(ErrUnknown, err)
	}
	if refused != nil {
		refused.Message = ""
		r.Diagnostics = append(r.Diagnostics, *refused)
		r.Findings = append(r.Findings, lint.Finding{Code: "server_error_" + refused.Code, File: j.File, Line: refused.Line, Column: refused.Column})
	}
	list, err := t.Objects(ctx)
	if err != nil {
		return r, errors.Join(ErrUnknown, err)
	}
	i := slices.IndexFunc(list, func(p Physical) bool { return p.Name == c.Target.Name && p.Kind == kind })
	if i < 0 {
		if err := g.forget(c.StableID); err != nil {
			return r, err
		}
		if refused == nil {
			r.Findings = append(r.Findings, lint.Finding{Code: "object_not_created", File: j.File})
		}
		return r, nil
	}
	record.PhysicalID = list[i].ID
	if _, err := g.put(record); err != nil {
		return r, err
	}
	back, err := t.Readback(ctx, list[i], string(j.SQL))
	if err != nil {
		return r, err
	}
	r.Readback = &back
	if !back.Valid || warned {
		d, err := t.Diagnose(ctx, list[i])
		if err != nil {
			return r, err
		}
		f := lint.Finding{Code: "object_invalid", File: j.File}
		if d != nil {
			d.Message = ""
			r.Diagnostics = append(r.Diagnostics, *d)
			f.Line, f.Column, f.Hint = d.Line, d.Column, "server error "+d.Code
		}
		r.Findings = append(r.Findings, f)
	}
	for _, code := range judge(c, g.Identity.Namespace, back) {
		r.Findings = append(r.Findings, lint.Finding{Code: code, File: j.File})
	}
	// The object has to be the only change, even if the text got past lint.
	if _, foreign, err := g.reconcile(ctx, t); err != nil {
		return r, err
	} else if len(foreign) > 0 {
		r.Findings = append(r.Findings, lint.Finding{Code: "unexpected_object", File: j.File})
	}
	if len(r.Findings) == 0 {
		r.Status = "compiled"
	}
	return r, nil
}

func routineKind(c progctx.Context) string {
	if c.Target.Kind == Procedure || c.Target.Kind == Trigger {
		return c.Target.Kind
	}
	return Function
}

// judge compares the stored object with the planned one.
func judge(c progctx.Context, namespace string, b Readback) []string {
	var out []string
	if !b.Exists {
		return []string{"object_not_found"}
	}
	if !b.SourceStored {
		out = append(out, "stored_source_differs")
	}
	same := c.Target.Returns != nil && b.Returns != nil && b.Returns.Type == c.Target.Returns.Type
	switch routineKind(c) {
	case Procedure:
		same = c.Target.Returns == nil && b.Returns == nil
	case Trigger:
		same = c.Target.Returns == nil && b.Returns == nil && len(c.Target.Parameters) == 0
		if !matchesTrigger(c, namespace, b.Trigger, b.Dependencies) {
			out = append(out, "trigger_binding_differs")
		}
	}
	if routineKind(c) != Trigger && b.Trigger != nil {
		out = append(out, "unexpected_trigger")
	}
	same = same && len(b.Arguments) == len(c.Target.Parameters)
	for i := 0; same && i < len(b.Arguments); i++ {
		want := c.Target.Parameters[i]
		same = b.Arguments[i].Name == want.Name && b.Arguments[i].Type == want.Type && b.Arguments[i].Mode == want.Mode
	}
	if !same {
		out = append(out, "signature_differs")
	}
	for _, d := range b.Dependencies {
		known := d.Namespace == namespace && (d.Name == c.Target.Name ||
			slices.ContainsFunc(c.Relations, func(r progctx.Relation) bool { return r.Name == d.Name }) ||
			slices.ContainsFunc(c.Routines, func(r progctx.Routine) bool { return r.Name == d.Name }))
		if !known {
			out = append(out, "unexpected_dependency")
			break
		}
	}
	return out
}

// table keeps an identical table. A changed definition replaces it, which
// changes the dependencies of every routine compiled against the old one.
func (g *Registry) table(ctx context.Context, t Target, live map[string]Physical, spec TableSpec) error {
	return g.relation(ctx, t, live, spec, nil)
}

func (g *Registry) relation(ctx context.Context, t Target, live map[string]Physical, spec TableSpec, v *ViewSpec) error {
	kind := Table
	if v != nil {
		kind = View
		if _, ok := t.(ViewInspector); !ok {
			return ErrDependency
		}
	}
	sum := artifact.SHA256([]byte(spec.DDL))
	if p, ok := live[spec.StableID]; ok {
		if p.Kind != kind || p.Name != spec.Name {
			return ErrDependency
		}
		if g.Objects[spec.StableID].SQLSHA256 == sum {
			if v != nil {
				return g.verifyView(ctx, t, p, *v)
			}
			return nil
		}
		if err := g.drop(ctx, t, spec.StableID, p); err != nil {
			return err
		}
	}
	record, err := g.put(Record{StableID: spec.StableID, Kind: kind, Name: spec.Name, SQLSHA256: sum})
	if err != nil {
		return err
	}
	if err := t.CreateTable(ctx, spec.DDL); err != nil {
		var d *Diagnostic
		if errors.As(err, &d) {
			return errors.Join(err, g.forget(spec.StableID))
		}
		return errors.Join(ErrUnknown, err)
	}
	list, err := t.Objects(ctx)
	if err != nil {
		return errors.Join(ErrUnknown, err)
	}
	i := slices.IndexFunc(list, func(p Physical) bool { return p.Name == spec.Name && p.Kind == kind })
	if i < 0 {
		return errors.Join(artifact.ErrInvalid, g.forget(spec.StableID))
	}
	record.PhysicalID = list[i].ID
	if v != nil {
		record.ViewFingerprint, err = t.(ViewInspector).ViewFingerprint(ctx, list[i], *v)
		if err != nil || record.ViewFingerprint == "" {
			return errors.Join(ErrDependency, err)
		}
	}
	live[spec.StableID] = list[i]
	_, err = g.put(record)
	return err
}

func (g *Registry) drop(ctx context.Context, t Target, id string, p Physical) error {
	if err := t.Drop(ctx, p); err != nil {
		return errors.Join(ErrUnknown, err)
	}
	return g.forget(id)
}

// Removal is one line of the cleanup preview.
type Removal struct {
	StableID   string `json:"stable_id"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	PhysicalID int64  `json:"physical_id"`
}

// Inventory is what cleanup would do, and the input of its hash.
type Inventory struct {
	RunID        string    `json:"run_id"`
	Registration string    `json:"registration_hash"`
	Objects      []Removal `json:"objects"`
	// Unregistered objects are reported and never touched.
	Unregistered []Removal `json:"unregistered"`
}

// Preview lists objects in safe drop order. Remove triggers before their hosts.
func (g *Registry) Preview(ctx context.Context, t Target) (Inventory, error) {
	inv := Inventory{RunID: g.RunID, Registration: g.Hash, Objects: []Removal{}, Unregistered: []Removal{}}
	if err := t.Check(ctx, g.Registration); err != nil {
		return inv, err
	}
	live, foreign, err := g.reconcile(ctx, t)
	if err != nil {
		return inv, err
	}
	for id, p := range live {
		inv.Objects = append(inv.Objects, Removal{id, p.Kind, p.Name, p.ID})
	}
	for _, p := range foreign {
		inv.Unregistered = append(inv.Unregistered, Removal{"", p.Kind, p.Name, p.ID})
	}
	rank := map[string]int{Trigger: 1, Function: 2, Procedure: 3, View: 4, Table: 5}
	order := func(a, b Removal) int {
		if rank[a.Kind] != rank[b.Kind] {
			return rank[a.Kind] - rank[b.Kind]
		}
		if a.Kind != b.Kind {
			return strings.Compare(a.Kind, b.Kind)
		}
		return strings.Compare(a.Name, b.Name)
	}
	slices.SortFunc(inv.Objects, order)
	slices.SortFunc(inv.Unregistered, order)
	return inv, nil
}

// Remove drops exactly what a confirmed preview listed.
func (g *Registry) Remove(ctx context.Context, t Target, inv Inventory) error {
	for _, r := range inv.Objects {
		if o, ok := g.Objects[r.StableID]; !ok || o.PhysicalID != r.PhysicalID || o.Name != r.Name || o.Kind != r.Kind {
			return artifact.ErrInvalid
		}
		if err := g.drop(ctx, t, r.StableID, Physical{Name: r.Name, Kind: r.Kind, ID: r.PhysicalID}); err != nil {
			return err
		}
	}
	return nil
}

// Matches applies the same catalog contract when reviewing or deploying a
// previously compiled object. Validity is checked independently of CREATE.
func Matches(c progctx.Context, namespace string, b Readback) bool {
	return b.Valid && len(judge(c, namespace, b)) == 0
}
