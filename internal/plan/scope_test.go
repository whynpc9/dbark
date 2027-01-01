package plan_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

func TestApprovedDiscoveryInputs(t *testing.T) {
	p := plan.Plan{Contract: plan.Contract{FormatVersion: plan.FormatVersion,
		Source: catalog.Source{Kind: "sqlserver", Schemas: []string{"a", "b"}}}}
	a := catalog.Key{Kind: "table", Schema: "a", Name: "t"}
	b := catalog.Key{Kind: "table", Schema: "b", Name: "t"}
	ids := []string{a.ID(p.Source), b.ID(p.Source)}
	slices.Sort(ids)
	p.Scope = &plan.Scope{Coverage: plan.Coverage{Basis: "operator_checklist", Expected: ids}}
	src := config.Source{Kind: "sqlserver", Schemas: []string{"b", "a"}, ExpectedObjects: []catalog.Key{b, a}}
	if !p.MatchesSourceScope(src) || src.Schemas[0] != "b" || src.ExpectedObjects[0] != b {
		t.Fatal("equivalent scope rejected or reordered in place")
	}
	src.ExpectedObjects[0].Name = "different"
	if p.MatchesSourceScope(src) {
		t.Fatal("changed checklist of the same size accepted")
	}
	src.ExpectedObjects = nil
	if p.MatchesSourceScope(src) {
		t.Fatal("dropped checklist accepted")
	}
	p.FormatVersion, p.Scope = plan.TransformVersion, nil
	if !p.MatchesSourceScope(src) {
		t.Fatal("legacy schema selection rejected")
	}
	src.ExpectedObjects = []catalog.Key{}
	if p.MatchesSourceScope(src) {
		t.Fatal("legacy plan accepted an explicit checklist")
	}
}

func TestExclusionsRequireReviewAndDoNotEraseInventory(t *testing.T) {
	objects := []catalog.Object{basicTable("keep"), {Schema: "dbo", Kind: "view", Name: "manual"}}
	p := build(t, objects, nil)
	idx := slices.IndexFunc(p.Objects, func(o plan.Entry) bool { return o.Kind == "view" })
	if p.Executable || p.Objects[idx].Decision != plan.Blocked {
		t.Fatal("unsupported object implicitly excluded")
	}
	request := config.Exclusion{ObjectID: p.Objects[idx].StableID, Reason: "manual review", Approval: config.Approval{Ref: "EXC-13"}}
	makePlan := func(edit func(*config.Config)) plan.Plan {
		return build(t, objects, func(c *config.Config, _ *profile.Report) {
			c.Policy.Exclusions = []config.Exclusion{request}
			if edit != nil {
				edit(c)
			}
		})
	}
	draft := makePlan(nil)
	if draft.Executable || draft.Objects[idx].Decision != plan.OverrideRequired || draft.Objects[idx].Exclusion.Approved {
		t.Fatal("draft exclusion applied")
	}
	request.Hash = draft.Objects[idx].Exclusion.Hash
	approved := makePlan(nil)
	excluded := approved.Objects[idx]
	if !approved.Executable || len(approved.Objects) != 2 || len(approved.Tables()) != 1 || approved.Tables()[0].Name != "keep" ||
		excluded.Decision != plan.Excluded || !excluded.Exclusion.Approved || excluded.Exclusion.Ref != request.Ref ||
		excluded.Exclusion.Hash != request.Hash || excluded.Exclusion.Reason != request.Reason ||
		len(approved.Scope.Coverage.Expected) != 2 || len(approved.Scope.Coverage.Approved) != 1 ||
		!slices.Contains(approved.Scope.Unverified, "independent_database_checklist") || !slices.Contains(approved.Scope.Unverified, "largest_table_bytes") {
		t.Fatal("incorrect disclosure")
	}
	dir := filepath.Join(t.TempDir(), "plan")
	if err := approved.Publish(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Read(filepath.Join(dir, "plan.json"), approved.PlanHash); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*config.Config){
		func(c *config.Config) { c.Policy.Exclusions[0].ObjectID = strings.Repeat("a", 64) },
		func(c *config.Config) { c.Policy.Exclusions[0].Reason = "another" },
		func(c *config.Config) { c.Policy.Exclusions[0].Ref = "another" },
		func(c *config.Config) { c.Target.Namespace = "another" },
	} {
		if q := makePlan(edit); q.Executable || q.PlanHash == approved.PlanHash {
			t.Fatal("stale exclusion reused")
		}
	}
	objects[1].DefinitionDigest = strings.Repeat("b", 64)
	if q := makePlan(nil); q.Executable || q.Objects[idx].Exclusion.Approved {
		t.Fatal("changed definition retained exclusion")
	}
	approved.Objects[idx].Exclusion.Reason = "substitute"
	approved.PlanHash, _ = approved.Hash()
	if err := approved.Publish(filepath.Join(t.TempDir(), "edited")); err == nil {
		t.Fatal("self-hashed substitute accepted")
	}
}

func TestExclusionCannotHideVisibilityGapsOrDependencies(t *testing.T) {
	c, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	src := catalog.Source{Kind: "sqlserver", Database: "db", ProductVersion: "16", ServerFingerprint: "id", Schemas: []string{"dbo"}}
	omit := basicTable("omit")
	keep := basicTable("keep")
	omitID := omit.Key().ID(src)
	check := func(objects []catalog.Object, gaps []catalog.Gap) plan.Plan {
		t.Helper()
		inv, err := catalog.Seal(catalog.Snapshot{Source: src, Objects: objects, Gaps: gaps})
		if err != nil {
			t.Fatal(err)
		}
		c.Policy.Exclusions = []config.Exclusion{{ObjectID: omitID, Reason: "not migrated", Approval: config.Approval{Ref: "EXC-42"}}}
		draft, err := plan.Build(inv, c, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range draft.Objects {
			if e.Exclusion != nil {
				c.Policy.Exclusions[0].Hash = e.Exclusion.Hash
			}
		}
		out, err := plan.Build(inv, c, r)
		if err != nil {
			t.Fatal(err)
		}
		if out.Executable {
			t.Fatal("exclusion made unsafe scope executable")
		}
		return out
	}
	q := check([]catalog.Object{omit}, nil)
	if !slices.Contains(q.Blockers, "empty_scope") {
		t.Fatal("empty run")
	}
	q = check([]catalog.Object{omit, keep}, []catalog.Gap{{Scope: "[dbo].[omit]", Reason: "row_security"}})
	if q.InventoryComplete || q.Tables()[0].Decision != plan.Unverified {
		t.Fatal("visibility gap concealed by exclusion")
	}
	keep.Dependencies = []catalog.Dependency{{Kind: "expression", ObjectID: omitID}}
	q = check([]catalog.Object{omit, keep}, nil)
	if !slices.Contains(q.Tables()[0].Reasons, "excluded_dependency") {
		t.Fatal("dangling reference allowed")
	}
}

func TestInspectionPlatformDoesNotInvalidateApprovals(t *testing.T) {
	c, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	inventory := func(platform, collation string) catalog.Inventory {
		t.Helper()
		table := basicTable("keep")
		view := catalog.Object{Schema: "dbo", Kind: "view", Name: "skip"}
		inv, err := catalog.Seal(catalog.Snapshot{
			Source:  catalog.Source{Kind: "sqlserver", Database: "db", ProductVersion: "16", ServerFingerprint: "fp", Schemas: c.Source.Schemas},
			Objects: []catalog.Object{table, view},
			Discovery: &catalog.Discovery{
				Database:    []catalog.Key{table.Key(), view.Key()},
				Environment: catalog.Environment{ClientPlatform: platform, Collation: collation},
			},
		})
		if err != nil || inv.Discovery.Environment.ClientPlatform != platform {
			t.Fatal("sealing lost platform disclosure", err)
		}
		return inv
	}
	linux := inventory("linux/amd64", "Latin1_General_100_CS_AS")
	windows := inventory("windows/amd64", "Latin1_General_100_CS_AS")
	if linux.InventoryHash != windows.InventoryHash {
		t.Error("inspection platform changed inventory hash")
	}
	c.Target.SchemaMappings[0].Prefix = "d_"
	c.Policy.PrefixApproval = &config.Approval{Ref: "MAP-13"}
	viewID := (catalog.Key{Schema: "dbo", Kind: "view", Name: "skip"}).ID(linux.Source)
	c.Policy.Exclusions = []config.Exclusion{{ObjectID: viewID, Reason: "manual deployment", Approval: config.Approval{Ref: "EXC-13"}}}
	draft, err := plan.Build(linux, c, r)
	if err != nil {
		t.Fatal(err)
	}
	c.Policy.PrefixApproval.Hash = draft.Scope.Prefix.Hash
	for _, o := range draft.Objects {
		if o.Exclusion != nil {
			c.Policy.Exclusions[0].Hash = o.Exclusion.Hash
		}
	}
	p, err := plan.Build(linux, c, r)
	if err != nil || !p.Executable || p.Scope.Environment.ClientPlatform != "linux/amd64" {
		t.Fatal("expected executable plan with platform disclosure", err)
	}
	q, err := p.Rebuild(windows, c, r)
	if err != nil || !q.Executable || q.PlanHash != p.PlanHash || q.Scope.Environment.ClientPlatform != "windows/amd64" {
		t.Fatal("another inspection client invalidated the approved plan", err)
	}
	q.Scope.Environment.Collation = "Latin1_General_100_CI_AS"
	if hash, err := q.Hash(); err != nil || hash == p.PlanHash {
		t.Fatal("plan hash ignored a source collation edit", err)
	}
	changed := inventory("windows/amd64", "Latin1_General_100_CI_AS")
	if q, err := p.Rebuild(changed, c, r); err != nil || q.Executable || q.PlanHash == p.PlanHash || q.InventoryHash == p.InventoryHash {
		t.Fatal("source collation change failed to invalidate approval", err)
	}
}
