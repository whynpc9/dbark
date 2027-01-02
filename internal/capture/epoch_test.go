package capture

import (
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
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
	makeInventory := func(digest, kind string) catalog.Inventory {
		t.Helper()
		inv, err := catalog.Seal(catalog.Snapshot{Source: catalog.Source{Kind: "sqlserver", ServerFingerprint: "instance", Database: "db", ProductVersion: "16"},
			Objects: []catalog.Object{{Schema: "dbo", Name: "tr", Parent: "t", Kind: "sql_trigger", DefinitionDigest: digest,
				Structure: catalog.Structure{Dependencies: []catalog.Dependency{{Kind: kind}, {Kind: "parent", ObjectID: "host"}}}}}})
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	old := makeInventory("body", "expression")
	p := plan.Plan{Contract: plan.Contract{FormatVersion: plan.ViewVersion, InventoryHash: old.InventoryHash, Objects: []plan.Entry{{Object: old.Objects[0], Decision: plan.Excluded, Exclusion: &plan.Exclusion{Approval: plan.Approval{Approved: true}}}}}}
	got, err := matchLiveInventory(p, makeInventory("body", catalog.TriggerTransition))
	if err != nil || got.InventoryHash != p.InventoryHash || !slices.Equal(got.Objects[0].Dependencies, old.Objects[0].Dependencies) {
		t.Fatal("legacy transition not recovered", err)
	}
	if _, err := matchLiveInventory(p, makeInventory("new body", catalog.TriggerTransition)); err == nil {
		t.Error("definition drift")
	}
	p.DeferredTriggers = &plan.DeferredTriggers{FormatVersion: plan.DeferredTriggerVersion}
	if _, err := matchLiveInventory(p, makeInventory("body", catalog.TriggerTransition)); err == nil {
		t.Error("legacy projection used for deferred trigger")
	}
	p.DeferredTriggers = nil
	p.Objects[0].Exclusion.Approved = false
	if _, err := matchLiveInventory(p, makeInventory("body", catalog.TriggerTransition)); err == nil {
		t.Error("legacy projection without explicit exclusion")
	}
}
