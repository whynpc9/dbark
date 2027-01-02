package plan_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/bundle"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
	"github.com/whynpc9/dbark/internal/structure"
)

type prereqCase struct {
	inv  catalog.Inventory
	cfg  config.Config
	r    profile.Report
	base plan.Plan
	spec bundle.Specification
	sql  map[string][]byte
}

func scalar(name string) catalog.Object {
	return catalog.Object{Schema: "dbo", Kind: "sql_scalar_function", Name: name, DefinitionDigest: artifact.SHA256([]byte("source " + name))}
}

func uses(fn catalog.Object, ordinal int) catalog.Dependency {
	return catalog.Dependency{Kind: "expression", ObjectID: viewID(fn), SourceColumn: ordinal}
}

func checkCall(fn catalog.Object) catalog.Object {
	r := structure.Rule{Kind: structure.Check}
	r.ParseCalls("([dbo]." + catalog.QuoteSQLServer(fn.Name) + "([i])>(0))")
	o := related("positive", r)
	o.Dependencies = []catalog.Dependency{uses(fn, 0)}
	return o
}

func draftPrereq(t *testing.T, objects ...catalog.Object) prereqCase {
	t.Helper()
	c, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c.Security.EncryptionKeyEnv = "PREREQ_OPERATOR"
	t.Setenv(c.Security.EncryptionKeyEnv, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32)))
	r, err := profile.Read("../../evidence/programmability/dm8/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := catalog.Seal(catalog.Snapshot{Source: catalog.Source{Kind: "sqlserver", ServerFingerprint: "source", Database: "db", ProductVersion: "16", Schemas: c.Source.Schemas}, Objects: objects})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range inv.Objects {
		if o.Kind == "sql_scalar_function" || o.Kind == "sql_trigger" {
			c.Policy.Exclusions = append(c.Policy.Exclusions, config.Exclusion{ObjectID: o.StableID, Reason: "independent review", Approval: config.Approval{Ref: "DB-43"}})
		}
	}
	draft, err := plan.Build(inv, c, r)
	if err != nil {
		t.Fatal(err)
	}
	for i := range c.Policy.Exclusions {
		e := &c.Policy.Exclusions[i]
		for _, o := range draft.Objects {
			if o.StableID == e.ObjectID {
				e.Hash = o.Exclusion.Hash
			}
		}
	}
	base, err := plan.Build(inv, c, r)
	if err != nil || base.Executable || base.FormatVersion != plan.PrereqVersion {
		t.Fatal("unreviewed call was not blocked", err)
	}
	h := func(s string) string { return artifact.SHA256([]byte(s)) }
	f := prereqCase{inv, c, r, base, bundle.Specification{
		RunID: "test", BasePlanHash: base.PlanHash, InventoryHash: h("inventory"), TriageHash: h("triage"),
		ProfileHash: r.Profile.ID, TargetIdentity: h("target"), Namespace: c.Target.Namespace,
	}, map[string][]byte{}}
	for _, o := range base.Objects {
		if o.Kind != "sql_scalar_function" {
			continue
		}
		id := o.StableID
		f.sql[id] = []byte("secret body " + id)
		u := bundle.Function{
			Arity: 1, Deterministic: true, StableID: id, Kind: inventory.ScalarFunction, Name: o.PhysicalName(), Needs: []string{},
			Conditions:    disposition.Conditions{Mode: disposition.Tested, Catalog: disposition.CatalogVersion, Decisions: []string{}, Differences: []string{}},
			TestSuiteHash: h("suite"), TestResultHash: h("result"), TargetSQLHash: artifact.SHA256(f.sql[id]),
			ReviewHash: h("review"), ApprovalHash: h("approval"), Signer: h("signer"), Approver: "operator", Method: "ed25519", ReadbackHash: h("readback"),
		}
		for _, d := range o.Dependencies {
			u.Needs = append(u.Needs, d.ObjectID)
		}
		slices.Sort(u.Needs)
		f.spec.Units = append(f.spec.Units, u)
	}
	return f
}

func (f prereqCase) build() (plan.Plan, error) {
	b, err := bundle.New(f.spec, f.cfg.Security.EncryptionKeyEnv)
	if err != nil {
		return plan.Plan{}, err
	}
	return plan.BuildWithPrerequisites(f.inv, f.cfg, f.r, b, f.sql)
}

func TestAuthenticatedPrerequisitePlan(t *testing.T) {
	fn := scalar("safe")
	f := draftPrereq(t, basicTable("t"), fn, checkCall(fn))
	p, err := f.build()
	if err != nil || !p.Executable || p.PlanHash == f.base.PlanHash || p.Prerequisites == nil {
		t.Fatal("approved check", err, p.Blockers)
	}
	if _, err := p.SandboxTable(p.Tables()[0], "OTHER_SANDBOX"); err == nil {
		t.Fatal("migration-qualified function in sandbox DDL")
	}
	if i := slices.Index(p.DAG, "control_tables"); i <= 0 || p.DAG[i-1] != "prerequisite_functions" {
		t.Fatal("late prerequisites")
	}
	ddl, err := p.DDL()
	if err != nil || !bytes.Contains(ddl, []byte(`"MIGRATION_TARGET"."safe"("i")`)) || bytes.Contains(ddl, []byte("secret body")) {
		t.Fatal("bad function rendering")
	}
	repeated, err := f.build()
	if err != nil || repeated.PlanHash != p.PlanHash || bytes.Equal(repeated.PrerequisiteSQL, p.PrerequisiteSQL) {
		t.Fatal("nonce or plan instability")
	}
	dir := filepath.Join(t.TempDir(), "published")
	if err := p.Publish(dir); err != nil {
		t.Fatal(err)
	}
	live, err := plan.Read(filepath.Join(dir, "plan.json"), p.PlanHash)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := live.PrerequisiteStatement(viewID(fn), "run"); err == nil {
		t.Fatal("plaintext loaded before authentication")
	}
	env := f.cfg.Security.EncryptionKeyEnv
	if live.Unlock(env) != nil {
		t.Fatal("locked")
	}
	a, mark, err := live.PrerequisiteStatement(viewID(fn), "run")
	_, other, _ := live.PrerequisiteStatement(viewID(fn), "other")
	if err != nil || len(mark) != 64 || mark == other || !bytes.Equal(a, f.sql[viewID(fn)]) {
		t.Fatal("unbound statement")
	}
	raw, _ := json.Marshal(live)
	if bytes.Contains(raw, []byte("secret body")) {
		t.Fatal("exposed SQL")
	}
	if q, err := live.Rebuild(f.inv, f.cfg, f.r); err != nil || q.PlanHash != p.PlanHash {
		t.Fatal("reinspection mismatch", err)
	}
	live.PrerequisiteSQL[0] ^= 1
	if live.Unlock(env) == nil {
		t.Fatal("corrupt ciphertext")
	}
	if _, _, err := live.PrerequisiteStatement(viewID(fn), "run"); err == nil {
		t.Fatal("stale decrypted body")
	}
	f.spec.Units[0].ApprovalHash = artifact.SHA256([]byte("another approval"))
	changed, err := f.build()
	if err != nil || changed.PlanHash == p.PlanHash || changed.Prerequisites.Hash == p.Prerequisites.Hash {
		t.Fatal("approval change not bound")
	}
	if _, err := plan.Read(filepath.Join(dir, "plan.json"), changed.PlanHash); err == nil {
		t.Fatal("replayed approval")
	}
}

func TestPrerequisiteRefusals(t *testing.T) {
	fn := scalar("safe")
	for name, edit := range map[string]func(*prereqCase){
		"wrong draft":        func(f *prereqCase) { f.spec.BasePlanHash = artifact.SHA256([]byte("wrong")) },
		"wrong profile":      func(f *prereqCase) { f.spec.ProfileHash = artifact.SHA256([]byte("other")) },
		"wrong namespace":    func(f *prereqCase) { f.spec.Namespace = "OTHER" },
		"wrong name":         func(f *prereqCase) { f.spec.Units[0].Name = "changed" },
		"missing proof":      func(f *prereqCase) { f.spec.Units[0].ApprovalHash = "" },
		"wrong arity":        func(f *prereqCase) { f.spec.Units[0].Arity = 2 },
		"missing body":       func(f *prereqCase) { delete(f.sql, viewID(fn)) },
		"changed body":       func(f *prereqCase) { f.sql[viewID(fn)] = []byte("other") },
		"extra body":         func(f *prereqCase) { f.sql["other"] = []byte("other") },
		"changed policy":     func(f *prereqCase) { f.cfg.Policy.Exclusions[0].Reason = "changed" },
		"wrong verification": func(f *prereqCase) { f.cfg.Verification.Level = "sampled" },
		"unmeasured":         func(f *prereqCase) { f.r.Functions = nil },
	} {
		t.Run(name, func(t *testing.T) {
			f := draftPrereq(t, basicTable("t"), fn, checkCall(fn))
			edit(&f)
			if _, err := f.build(); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	for _, name := range []string{"Ｔ", "T", "DDL_STEPS", "TABLE_RECEIPTS", "fn$DAUX"} {
		u := scalar(name)
		f := draftPrereq(t, basicTable("t"), u, checkCall(u))
		if _, err := f.build(); err == nil {
			t.Fatal("reserved or normalized collision", name)
		}
	}
}

func TestOnlyResolvedUsesAuthorizePrerequisites(t *testing.T) {
	fn := scalar("safe")
	for _, dep := range []catalog.Dependency{{Kind: catalog.AmbiguousFunction, ObjectID: viewID(fn)}, {Kind: "expression"},
		{Kind: "expression", ObjectID: viewID(fn), TargetColumn: 1}, uses(fn, 1), uses(scalar("other"), 0), {Kind: "foreign_key", ObjectID: viewID(fn)},
		{Kind: "trigger_transition"}, {Kind: "trigger_transition", ObjectID: viewID(fn)}} {
		call := checkCall(fn)
		call.Dependencies = []catalog.Dependency{dep}
		f := draftPrereq(t, basicTable("t"), fn, call)
		if _, err := f.base.PrerequisiteIDs(); err == nil {
			t.Fatal("matched a non-call edge", dep)
		}
		if _, err := f.build(); err == nil {
			t.Fatal("authorized by name alone")
		}
	}
	other := scalar("unused")
	f := draftPrereq(t, basicTable("t"), fn, other, checkCall(fn))
	if ids, err := f.base.PrerequisiteIDs(); err != nil || !slices.Equal(ids, []string{viewID(fn)}) {
		t.Fatal("wrong closure")
	}
	if _, err := f.build(); err == nil {
		t.Fatal("accepted unrelated approved function")
	}
	fn.Dependencies = []catalog.Dependency{uses(other, 0)}
	f = draftPrereq(t, basicTable("t"), fn, other, checkCall(fn))
	p, err := f.build()
	if err != nil || !p.Executable || !slices.Equal(p.Prerequisites.DAG, []string{viewID(other), viewID(fn)}) {
		t.Fatal("missing transitive dependency", err)
	}
	fn.Dependencies = []catalog.Dependency{uses(basicTable("t"), 0)}
	f = draftPrereq(t, basicTable("t"), fn, checkCall(fn))
	if _, err := f.base.PrerequisiteIDs(); err == nil {
		t.Fatal("function depends on an uncreated table")
	}
}

func TestMixedPrerequisiteDependencies(t *testing.T) {
	fn := scalar("safe")
	check := checkCall(fn)
	check.Dependencies = append(check.Dependencies, catalog.Dependency{Kind: "expression"})
	f := draftPrereq(t, basicTable("t"), fn, check)
	p, err := f.build()
	if err != nil || p.Executable {
		t.Fatal("missing blocker", err)
	}
	o := find(t, p, "positive")
	if !slices.Contains(o.Reasons, "unresolved_dependency") || slices.Contains(o.Reasons, "missing_prerequisite_dependency") {
		t.Fatal(o.Reasons)
	}
	for _, b := range o.Bindings {
		if (b.ObjectID == viewID(fn)) != (b.Status == "prerequisite") {
			t.Fatal("wrong dependency released")
		}
	}
	r := structure.Rule{Kind: structure.Default, Column: "i"}
	r.ParseCalls("dbo.safe(1)")
	def := related("default_value", r)
	def.Dependencies = []catalog.Dependency{uses(fn, 0)}
	f = draftPrereq(t, basicTable("t"), fn, def)
	p, err = f.build()
	o = find(t, p, def.Name)
	if err != nil || p.Executable || !slices.Equal(o.Reasons, []string{"dm8_default_requires_for_calculate", "missing_prerequisite_dependency"}) || o.Bindings[0].Status != "missing_prerequisite" {
		t.Fatal("dynamic default silently omitted or misclassified", err, o.Reasons)
	}
	f.spec.Units[0].ForCalculate = true
	f.spec.Units[0].Deterministic = false
	p, err = f.build()
	if err != nil || !p.Executable || find(t, p, def.Name).Bindings[0].Status != "prerequisite" {
		t.Fatal("calculation function did not satisfy DEFAULT", err, p.Blockers, find(t, p, def.Name).Reasons)
	}
	ddl, err := p.DDL()
	if err != nil || !strings.Contains(string(ddl), `DEFAULT ("MIGRATION_TARGET"."safe"(1))`) {
		t.Fatal("qualified dynamic DEFAULT absent from DDL", err)
	}
	if _, reason := structure.ParseCalls(structure.Default, "dbo.safe(i)"); reason == "" {
		t.Fatal("default with a column reference accepted")
	}
}

func TestPrerequisiteGeneratedAndView(t *testing.T) {
	fn := scalar("safe")
	table := basicTable("t")
	gen := &structure.Rule{Kind: structure.Generated, Column: "g", Deterministic: true, Precise: true}
	gen.ParseCalls("dbo.safe(i)")
	table.Columns = append(table.Columns, catalog.Column{Ordinal: 2, Name: "g", Type: "int", MaxBytes: 4, Precision: 10, Features: []string{"computed"}, Generated: gen})
	table.Dependencies = []catalog.Dependency{uses(fn, 2)}
	v := viewObject("v", "SELECT dbo.safe(i) AS i FROM dbo.t", table, fn)
	def := sqlsyntax.FreezeViewCalls(sqlsyntax.Source{Dialect: sqlsyntax.SQLServer, SQL: "CREATE VIEW dbo.v AS SELECT dbo.safe(i) AS i FROM dbo.t"})
	v.View = &def
	f := draftPrereq(t, table, fn, v)
	p, err := f.build()
	if err != nil || !p.Executable || len(p.Views()) != 1 || p.Tables()[0].Writable(2) {
		t.Fatal("missing generation or view", err, p.Blockers, find(t, p, "t").Reasons, find(t, p, "v").Reasons)
	}
	ddl, err := p.DDL()
	if err != nil || strings.Count(string(ddl), `"MIGRATION_TARGET"."safe"(`) != 2 {
		t.Fatal("mapped calls")
	}
	f.spec.Units[0].ForCalculate = true
	f.spec.Units[0].Deterministic = false
	p, err = f.build()
	if err != nil || p.Executable || !slices.Contains(find(t, p, "t").Reasons, "column_2_function_not_deterministic") || find(t, p, "t").Bindings[0].Status != "missing_prerequisite" {
		t.Fatal("volatile computed column accepted")
	}
}

func TestPrerequisiteManualViewCannotDropCall(t *testing.T) {
	fn, table := scalar("safe"), basicTable("t")
	view := viewObject("v", "SELECT dbo.safe(i) AS i FROM dbo.t", table, fn)
	def := sqlsyntax.FreezeViewCalls(sqlsyntax.Source{Dialect: sqlsyntax.SQLServer, SQL: "CREATE VIEW dbo.v AS SELECT dbo.safe(i) AS i FROM dbo.t"})
	view.View = &def
	f := draftPrereq(t, table, fn, view)
	p, err := f.build()
	if err != nil || !p.Executable || len(p.Views()) != 1 {
		t.Fatal("automatic projection refused", err)
	}
	original := p.Views()[0]
	f.cfg.Policy.ViewOverrides = []config.ViewOverride{{
		SHA256: strings.Repeat("a", 64),
		Approval: config.ViewApproval{
			ID: original.StableID, SourceDigest: original.DefinitionDigest, Grammar: sqlsyntax.Grammar, Target: original.TargetName,
			Dependencies: original.Conversion.Dependencies, Columns: original.Conversion.Columns,
			Ref: "DBA-43", Reason: "replace call", TestRecord: "T-1",
		},
		Definition: sqlsyntax.FreezeView(sqlsyntax.Source{Dialect: sqlsyntax.PostgreSQL, SQL: `SELECT "i" FROM "MIGRATION_TARGET"."t"`}),
	}}
	base, err := plan.Build(f.inv, f.cfg, f.r)
	if err != nil || base.Executable {
		t.Fatal("manual override removed the need for a signed function")
	}
	f.spec.BasePlanHash = base.PlanHash
	p, err = f.build()
	if err != nil || p.Executable || !slices.Contains(find(t, p, "v").Reasons, "view_override_function_dependency") {
		t.Fatal("manual override changed the approved call", err)
	}
}

func TestPrerequisiteIndependentStructureApprovals(t *testing.T) {
	fn := scalar("safe")
	table, check := basicTable("t"), checkCall(fn)
	check.Rule.Disabled, check.Rule.Untrusted = true, true
	gen := &structure.Rule{Kind: structure.Generated, Column: "g", Deterministic: true, Precise: true, Persisted: true}
	gen.ParseCalls("dbo.safe(i)")
	table.Columns = append(table.Columns, catalog.Column{Ordinal: 2, Name: "g", Type: "int", MaxBytes: 4, Precision: 10, Features: []string{"computed"}, Generated: gen})
	table.Dependencies = []catalog.Dependency{uses(fn, 2)}
	f := draftPrereq(t, table, check, fn)
	if p, err := f.build(); err != nil || p.Executable {
		t.Fatal("function approval authorized an independent structure change", err)
	}
	f.cfg.Policy.StructureApprovals = []config.StructureApproval{
		{ObjectID: viewID(table), Column: 2, Action: "virtualize", Approval: config.Approval{Ref: "COLUMN"}},
		{ObjectID: viewID(check), Action: "validate", Approval: config.Approval{Ref: "CHECK"}},
	}
	draft, err := plan.Build(f.inv, f.cfg, f.r)
	if err != nil || draft.Executable {
		t.Fatal(err)
	}
	for i, name := range []string{"t", check.Name} {
		o := find(t, draft, name)
		if len(o.Changes) != 1 || o.Changes[0].Hash == "" || o.Changes[0].Approved {
			t.Fatal("blocked draft cannot request separate approval", name, o.Reasons)
		}
		f.cfg.Policy.StructureApprovals[i].Hash = o.Changes[0].Hash
	}
	base, err := plan.Build(f.inv, f.cfg, f.r)
	if err != nil || base.Executable {
		t.Fatal("structure approval authorized the missing function", err)
	}
	if _, err := f.build(); err == nil {
		t.Fatal("stale base after approval change")
	}
	f.spec.BasePlanHash = base.PlanHash
	p, err := f.build()
	if err != nil || !p.Executable || !find(t, p, check.Name).Changes[0].Approved || !find(t, p, "t").Changes[0].Approved {
		t.Fatal("cyclic approval requirement", err, p.Blockers)
	}
	if err := p.Publish(filepath.Join(t.TempDir(), "final")); err != nil {
		t.Fatal("cannot replay approved structure", err)
	}
}

func TestPrerequisiteProtocolIsolation(t *testing.T) {
	fn := scalar("safe")
	f := draftPrereq(t, basicTable("t"), fn, checkCall(fn))
	dir := t.TempDir()
	path := filepath.Join(dir, "inventory.json")
	inv := f.inv
	if err := artifact.ReplaceJSON(path, inv); err != nil {
		t.Fatal(err)
	}
	if got, err := catalog.Read(path); err != nil || got.FormatVersion != catalog.PrereqVersion {
		t.Fatal("current inventory rejected", err)
	}
	inv.FormatVersion = catalog.FormatVersion
	if err := artifact.ReplaceJSON(path, inv); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Read(path); err == nil {
		t.Fatal("new call on old inventory")
	}
	for _, mutate := range []func(*plan.Plan){
		func(p *plan.Plan) { p.FormatVersion = plan.FormatVersion },
		func(p *plan.Plan) { p.PrerequisiteSQL = nil },
		func(p *plan.Plan) { p.Prerequisites = nil },
		func(p *plan.Plan) { p.DAG = append(p.DAG, "prerequisite_functions") },
		func(p *plan.Plan) {
			i := slices.Index(p.DAG, "prerequisite_functions")
			p.DAG[i], p.DAG[i+1] = p.DAG[i+1], p.DAG[i]
		},
		func(p *plan.Plan) { p.Prerequisites.Units[0].TargetSQLHash = artifact.SHA256([]byte("changed")) },
	} {
		p, err := f.build()
		if err != nil {
			t.Fatal(err)
		}
		mutate(&p)
		p.PlanHash, _ = p.Hash()
		if _, err := p.Embedded(p.PlanHash); err == nil {
			t.Fatal("self-hashed protocol substitution")
		}
	}
}

func TestPrerequisiteBlockedCallersCannotSelectBySpelling(t *testing.T) {
	fn := scalar("safe")
	for _, test := range []struct {
		expr    string
		ordinal int
	}{
		{"other.safe(i)>0", 0}, {"dbo.unrelated(i)>0", 0}, {"dbo.safe(i)>0", 2}, {"dbo.safe(i)>0 AND dbo.safe(i,i)>0", 0}, {"i>0 /* dbo.safe(i) */", 0},
	} {
		call := checkCall(fn)
		call.Rule.ParseCalls(test.expr)
		call.Dependencies = []catalog.Dependency{uses(fn, test.ordinal)}
		// A different valid caller keeps the new inventory protocol active.
		other := scalar("other")
		direct := checkCall(other)
		direct.Name = "other_check"
		f := draftPrereq(t, basicTable("t"), fn, other, call, direct)
		if _, err := f.build(); err == nil {
			t.Fatal("selected wrong call by name")
		}
		if ids, err := f.base.PrerequisiteIDs(); err == nil && !slices.Equal(ids, []string{viewID(other)}) {
			t.Fatal("bad selection")
		}
	}
}

func TestPrerequisiteSelectionHonorsDataScope(t *testing.T) {
	fn := scalar("safe")
	table := basicTable("t")
	gen := &structure.Rule{Kind: structure.Generated, Column: "g", Deterministic: true, Precise: true}
	gen.ParseCalls("dbo.safe(i)")
	table.Columns = append(table.Columns, catalog.Column{Ordinal: 2, Name: "g", Type: "int", MaxBytes: 4, Precision: 10, Features: []string{"computed"}, Generated: gen})
	table.Dependencies = []catalog.Dependency{uses(fn, 2)}
	f := draftPrereq(t, table, fn)
	f.cfg.Policy.StructureApprovals = []config.StructureApproval{{ObjectID: viewID(table), Column: 2, Action: "materialize", Approval: config.Approval{Ref: "STORE"}}}
	base, err := plan.Build(f.inv, f.cfg, f.r)
	if err != nil || base.Executable {
		t.Fatal("accepted materialization without its own dependency gate", err)
	}
	if _, err := base.PrerequisiteIDs(); err == nil {
		t.Fatal("a stored value selected a target function")
	}

	f = draftPrereq(t, basicTable("t"), fn, checkCall(fn))
	f.cfg.Policy.Exclusions = append(f.cfg.Policy.Exclusions, config.Exclusion{ObjectID: viewID(table), Reason: "exclude parent", Approval: config.Approval{Ref: "OUT"}})
	first, err := plan.Build(f.inv, f.cfg, f.r)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.Policy.Exclusions[1].Hash = find(t, first, "t").Exclusion.Hash
	base, err = plan.Build(f.inv, f.cfg, f.r)
	if err != nil || find(t, base, "t").Decision != plan.Excluded {
		t.Fatal("excluded parent fixture", err)
	}
	if _, err := base.PrerequisiteIDs(); err == nil {
		t.Fatal("an excluded parent authorized a function")
	}
}
