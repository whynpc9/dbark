package capture

import (
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

func TestMatchLiveInventoryForExcludedViews(t *testing.T) {
	inventory := func(digest string, deps ...catalog.Dependency) catalog.Inventory {
		t.Helper()
		inv, err := catalog.Seal(catalog.Snapshot{
			Source: catalog.Source{Kind: "sqlserver", ServerFingerprint: "instance", Database: "db", ProductVersion: "16"},
			Objects: []catalog.Object{{
				Schema: "dbo", Name: "v", Kind: "view", DefinitionDigest: digest,
				Structure: catalog.Structure{Dependencies: deps},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	original := inventory("original", catalog.Dependency{Kind: "expression"})
	live := func(digest string) catalog.Inventory {
		return inventory(digest, catalog.Dependency{Kind: catalog.AmbiguousFunction, ObjectID: "first"},
			catalog.Dependency{Kind: catalog.AmbiguousFunction, ObjectID: "second"})
	}
	approved := func(inv catalog.Inventory) plan.Plan {
		return plan.Plan{Contract: plan.Contract{
			FormatVersion: plan.ViewVersion, InventoryHash: inv.InventoryHash,
			Objects: []plan.Entry{{Object: inv.Objects[0], Decision: plan.Excluded,
				Exclusion: &plan.Exclusion{Approval: plan.Approval{Approved: true}}}},
		}}
	}
	legacy := approved(original)
	got, err := matchLiveInventory(legacy, live("original"))
	if err != nil || got.InventoryHash != original.InventoryHash || !slices.Equal(got.Objects[0].Dependencies, original.Objects[0].Dependencies) {
		t.Fatal("failed to reproduce excluded view's old anonymous dependency", err)
	}
	if _, err := matchLiveInventory(legacy, live("modified")); err == nil {
		t.Fatal("view definition drift ignored")
	}
	legacy.Objects[0].Exclusion.Approved = false
	if _, err := matchLiveInventory(legacy, live("original")); err == nil {
		t.Fatal("applied compatibility to an unapproved exclusion")
	}
	current := approved(live("original"))
	got, err = matchLiveInventory(current, live("original"))
	if err != nil || len(got.Objects[0].Dependencies) != 2 {
		t.Fatal("current inventory lost function identities", err)
	}
	if _, err := matchLiveInventory(current, original); err == nil {
		t.Fatal("accepted lost function identities")
	}
}

func TestMatchLiveInventoryForLegacyExcludedTriggers(t *testing.T) {
	for _, target := range []string{"dm8", "kingbasees", "oceanbase_mysql"} {
		t.Run(target, func(t *testing.T) { checkLegacyTriggerProjection(t, target) })
	}
}

func checkLegacyTriggerProjection(t *testing.T, target string) {
	cfg, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	path := "../../evidence/dm8/gateway/profile.json"
	if target != "dm8" {
		path = "../../evidence/targets/" + target + "/profile.json"
		cfg = config.Config{Source: config.Source{Kind: "sqlserver", Schemas: []string{"dbo"}}, Target: config.Target{Kind: target, Namespace: "dest", SchemaMappings: []config.SchemaMapping{{Source: "dbo"}}},
			Policy: config.Policy{Consistency: "frozen_writes", ExistingObjects: "fail", NoStableKey: "table_spool"}, Limits: config.Limits{ChunkTargetRows: 2, ChunkMaxBytes: 1 << 20}, Verification: config.Verification{Level: "full"}}
	}
	r, err := profile.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	source := catalog.Source{Kind: "sqlserver", ServerFingerprint: "source", Database: "db", ProductVersion: "16", Schemas: cfg.Source.Schemas}
	makeInventory := func(digest, kind, viewKind string) catalog.Inventory {
		t.Helper()
		keep := catalog.Object{Schema: "dbo", Name: "keep", Kind: "table", Structure: catalog.Structure{
			Columns:    []catalog.Column{{Ordinal: 1, Name: "i", Type: "int", MaxBytes: 4, Precision: 10}},
			PrimaryKey: []string{"i"},
		}}
		host := keep
		host.Name, host.Features = "t", []string{"dependent_object"}
		viewEdge := catalog.Dependency{Kind: viewKind}
		if viewKind == catalog.AmbiguousFunction {
			viewEdge.ObjectID = "candidate"
		}
		inv, err := catalog.Seal(catalog.Snapshot{Source: source, Objects: []catalog.Object{keep, host,
			{Schema: "dbo", Name: "tr", Parent: "t", Kind: "sql_trigger", DefinitionDigest: digest,
				Structure: catalog.Structure{Dependencies: []catalog.Dependency{{Kind: kind}, {Kind: "parent", ObjectID: host.Key().ID(source)}}}},
			{Schema: "dbo", Name: "v", Kind: "view", DefinitionDigest: "excluded_view", Structure: catalog.Structure{Dependencies: []catalog.Dependency{viewEdge}}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	old := makeInventory("body", "expression", "expression")
	for _, o := range old.Objects {
		if o.Name != "keep" {
			cfg.Policy.Exclusions = append(cfg.Policy.Exclusions, config.Exclusion{ObjectID: o.StableID, Reason: "legacy exclusion", Approval: config.Approval{Ref: "DB-39"}})
		}
	}
	p, err := plan.Build(old, cfg, r)
	if err != nil {
		t.Fatal(err)
	}
	for i, x := range cfg.Policy.Exclusions {
		for _, o := range p.Objects {
			if o.StableID == x.ObjectID {
				cfg.Policy.Exclusions[i].Hash = o.Exclusion.Hash
			}
		}
	}
	p, err = plan.Build(old, cfg, r)
	if err != nil || !p.Executable || p.DeferredTriggers != nil {
		t.Fatal("legacy plan", err, p.Blockers)
	}
	live := func() catalog.Inventory {
		return makeInventory("body", catalog.TriggerTransition, "expression")
	}
	checks := []catalog.Inventory{live()}
	combined := makeInventory("body", catalog.TriggerTransition, catalog.AmbiguousFunction)
	if target == "dm8" {
		checks = append(checks, combined)
	} else if _, err := matchLiveInventory(p, combined); err == nil {
		t.Fatal("erased a cross-route view binding")
	}
	for _, inv := range checks {
		got, err := matchLiveInventory(p, inv)
		if err != nil || got.InventoryHash != p.InventoryHash {
			t.Fatal("legacy transition not recovered", err)
		}
		if digest, err := inv.Snapshot.Hash(); err != nil || digest != inv.InventoryHash {
			t.Fatal("compatibility projection changed the current evidence", err)
		}
		if rebuilt, err := p.Rebuild(got, cfg, r); err != nil || rebuilt.PlanHash != p.PlanHash {
			t.Fatal("legacy approval changed", err)
		}
	}
	if _, err := matchLiveInventory(p, makeInventory("new body", catalog.TriggerTransition, "expression")); err == nil {
		t.Error("definition drift")
	}
	p.DeferredTriggers = &plan.DeferredTriggers{FormatVersion: plan.DeferredTriggerVersion}
	if _, err := matchLiveInventory(p, live()); err == nil {
		t.Error("legacy projection used for deferred trigger")
	}
	p.DeferredTriggers = nil
	p.Policy.Exclusions[0].Reason = "tampered"
	p.PlanHash, _ = p.Hash()
	if _, err := matchLiveInventory(p, live()); err == nil {
		t.Error("legacy projection with modified exclusion")
	}
}
