package triage

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

var source = catalog.Source{Kind: "sqlserver", Database: "d", ServerFingerprint: "s"}

func object(name, kind string, change ...func(*inventory.Object)) inventory.Object {
	o := inventory.Object{Schema: "dbo", Name: name, QualifiedName: "dbo." + name, Kind: kind, NativeKind: "sql_" + kind,
		Definition: inventory.Definition{State: inventory.Readable, SHA256: "x"}, Fingerprint: inventory.Fingerprint{Complete: true}, Dependencies: []inventory.Dependency{}}
	for _, f := range change {
		f(&o)
	}
	o.StableID = o.Key().ID(source)
	return o
}

func needs(o inventory.Object) func(*inventory.Object) {
	return depends(inventory.Dependency{Schema: "dbo", Name: o.Name, Kind: o.NativeKind, StableID: o.StableID, State: inventory.Resolved, Catalog: true, Parsed: true})
}

func depends(d inventory.Dependency) func(*inventory.Object) {
	return func(o *inventory.Object) { o.Dependencies = append(o.Dependencies, d) }
}

func feature(code string) func(*inventory.Object) {
	return func(o *inventory.Object) { o.Fingerprint.Features = append(o.Fingerprint.Features, code) }
}

func build(t *testing.T, ex Exclusions, objects ...inventory.Object) (Triage, inventory.Inventory) {
	t.Helper()
	inv, err := inventory.Seal(inventory.Snapshot{Source: source, Objects: objects})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Build(inv, ex)
	if err != nil {
		t.Fatal(err)
	}
	return got, inv
}

func verdict(r Triage, name string) string {
	for _, i := range r.Items {
		if i.QualifiedName == "dbo."+name {
			return fmt.Sprintf("%s %s %d", i.Verdict, strings.Join(i.Reasons, ","), i.Order)
		}
	}
	return "none"
}

func TestVerdicts(t *testing.T) {
	proc, fn := inventory.Procedure, inventory.ScalarFunction
	state := func(s string) func(*inventory.Object) {
		return func(o *inventory.Object) { o.Definition.State = s; o.Fingerprint.Complete = false }
	}
	base := object("base", fn)
	objects := []inventory.Object{
		base,
		object("clr", inventory.CLR, state(inventory.NoText)),
		object("xp", inventory.ExtendedProcedure, state(inventory.NoText)),
		object("calls_xp", proc, feature("extended_procedure")),
		object("cross", fn, feature("cross_database")),
		object("linked", proc, feature("linked_server"), feature("dynamic_sql")),
		object("secret", proc, state(inventory.Encrypted)),
		object("hidden", proc, state(inventory.NotVisible)),
		object("partial", fn, func(o *inventory.Object) { o.Fingerprint.Complete = false }),
		object("dynamic", proc, feature("dynamic_sql")),
		object("tx", proc, feature("transaction_control")),
		object("sets", proc, feature("multiple_result_sets")),
		object("ddl", inventory.DDLTrigger),
		object("syn", inventory.Synonym, state(inventory.NoText)),
		object("job", inventory.AgentJob),
		object("harmless", proc, feature("cte")),
		object("missing", fn, depends(inventory.Dependency{Name: "gone", State: inventory.Missing, Catalog: true, Parsed: true})),
		object("unsure", fn, depends(inventory.Dependency{Name: "t", State: inventory.Ambiguous, Catalog: true, Parsed: true})),
		object("catalog_only", fn, depends(inventory.Dependency{Schema: "dbo", Name: "t", State: inventory.Resolved, Catalog: true})),
		object("text_only", fn, depends(inventory.Dependency{Name: "t", State: inventory.Resolved, Parsed: true})),
		object("system", fn, depends(inventory.Dependency{Name: "objects", State: inventory.System, Parsed: true})),
		object("other_schema", fn, depends(inventory.Dependency{Schema: "x", Name: "f", Kind: "sql_scalar_function", StableID: "zz", State: inventory.Resolved, Catalog: true, Parsed: true})),
		object("uses_table", fn, depends(inventory.Dependency{Schema: "dbo", Name: "t", Kind: "table", StableID: "tt", State: inventory.Resolved, Catalog: true, Parsed: true})),
		object("caller", fn, needs(base)),
	}
	got, inv := build(t, Exclusions{}, objects...)
	for name, want := range map[string]string{
		"base": "agent_eligible  0", "clr": "blocked clr 0", "xp": "blocked extended_procedure 0", "calls_xp": "blocked extended_procedure 0",
		"cross": "blocked cross_database 0", "linked": "blocked dynamic_sql,linked_server 0", "secret": "blocked encrypted_definition 0",
		"hidden": "blocked definition_not_visible 0", "partial": "manual_only outline_partial 0", "dynamic": "manual_only dynamic_sql 0",
		"tx": "manual_only transaction_control 0", "sets": "manual_only multiple_result_sets 0", "ddl": "manual_only ddl_trigger 0",
		"syn": "manual_only record_only 0", "job": "manual_only record_only 0", "harmless": "agent_eligible  0", "missing": "blocked dependency_missing 0",
		"unsure": "manual_only dependency_ambiguous 0", "catalog_only": "manual_only dependency_disagreement 0", "text_only": "manual_only dependency_disagreement 0",
		"system": "agent_eligible  0", "other_schema": "blocked dependency_out_of_scope 0", "uses_table": "agent_eligible  0", "caller": "agent_eligible  1",
	} {
		if v := verdict(got, name); v != want {
			t.Errorf("%s: %q, want %q", name, v, want)
		}
	}
	for _, i := range got.Items {
		if i.QualifiedName == "dbo.catalog_only" && (len(i.Disagreements) != 1 || i.Disagreements[0] != Disagreement{Name: "dbo.t", OnlyIn: "catalog"}) {
			t.Error("disagreement", i.Disagreements)
		}
	}
	data, _ := got.Encode()
	if _, err := Check(data, inv, Exclusions{}); err != nil {
		t.Error("rejected its own result")
	}
	if _, err := Check([]byte(strings.Replace(string(data), `"blocked"`, `"agent_eligible"`, 1)), inv, Exclusions{}); err == nil {
		t.Error("accepted a changed verdict")
	}
}

func TestConsequencesOfDependencies(t *testing.T) {
	fn := inventory.ScalarFunction
	bad := object("bad", fn, feature("clr"))
	mid := object("mid", fn, needs(bad))
	top := object("top", fn, needs(mid))
	unused := object("unused", fn)
	user := object("user", fn, needs(unused))
	a, b := object("a", fn), object("b", fn)
	needs(b)(&a)
	needs(a)(&b)
	behind := object("behind", fn, needs(a))
	self := object("self", fn)
	needs(self)(&self)
	objects := []inventory.Object{bad, mid, top, unused, user, a, b, behind, self}

	var ex Exclusions
	if err := ex.Add(unused, "not used", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, _ := build(t, ex, objects...)
	for name, want := range map[string]string{
		"mid": "blocked dependency_blocked 1", "top": "blocked dependency_blocked 2", "unused": "excluded excluded_by_operator 0", "user": "blocked dependency_excluded 1",
		"a": "manual_only dependency_cycle -1", "b": "manual_only dependency_cycle -1", "behind": "manual_only dependency_cycle -1", "self": "agent_eligible  0",
	} {
		if v := verdict(got, name); v != want {
			t.Errorf("%s: %q, want %q", name, v, want)
		}
	}

	// An exclusion is about one version of the object.
	unused.Definition.SHA256 = "y"
	objects[3] = unused
	got, _ = build(t, ex, objects...)
	if v := verdict(got, "unused"); v != "agent_eligible exclusion_outdated 0" {
		t.Error("outdated exclusion", v)
	}
	if err := ex.Add(unused, "again", "billing", time.Now()); err != nil || len(ex.Items) != 1 {
		t.Fatal("replacement", ex.Items)
	}
	got, _ = build(t, ex, objects...)
	if v := verdict(got, "unused"); v != "excluded move_to_app 0" {
		t.Error("moved", v)
	}
	data, _ := ex.Encode()
	if back, err := DecodeExclusions(data); err != nil || !slices.Equal(back.Items, ex.Items) {
		t.Error("round trip", err)
	}
	if _, err := DecodeExclusions([]byte(strings.Replace(string(data), "again", "", 1))); err == nil {
		t.Error("accepted an exclusion without a reason")
	}
}
