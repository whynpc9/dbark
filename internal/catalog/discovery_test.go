package catalog_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
)

func TestDatabaseChecklistAndSelectedInventory(t *testing.T) {
	inside := catalog.Key{Schema: "dbo", Kind: "table", Name: "orders"}
	outside := catalog.Key{Schema: "other", Kind: "view", Name: "orders"}
	unknown := catalog.Key{Schema: "other", Kind: "table", Name: "missing"}
	snapshot := func(expected []catalog.Key) catalog.Snapshot {
		return catalog.Snapshot{
			Source:    catalog.Source{Kind: "sqlserver", Database: "db", ProductVersion: "16", ServerFingerprint: "fp", Schemas: []string{"dbo"}},
			Objects:   []catalog.Object{{Kind: inside.Kind, Schema: inside.Schema, Name: inside.Name}},
			Discovery: &catalog.Discovery{Database: []catalog.Key{outside, inside}, Expected: expected},
		}
	}
	path := filepath.Join(t.TempDir(), "inventory.json")
	read := func(inv catalog.Inventory) (catalog.Inventory, error) {
		t.Helper()
		data, err := json.Marshal(inv)
		if err != nil || os.WriteFile(path, data, 0600) != nil {
			t.Fatal("writing inventory", err)
		}
		return catalog.Read(path)
	}
	seal := func(s catalog.Snapshot) catalog.Inventory {
		t.Helper()
		inv, err := catalog.Seal(s)
		if err != nil {
			t.Fatal(err)
		}
		got, err := read(inv)
		if err != nil || got.InventoryHash != inv.InventoryHash {
			t.Fatal("cannot reopen inventory", err)
		}
		return got
	}
	baseline := seal(snapshot(nil))
	empty := seal(snapshot([]catalog.Key{}))
	if !baseline.Complete || baseline.Discovery.Expected != nil || empty.Complete || empty.Discovery.Expected == nil ||
		!slices.Equal(empty.Discovery.Unexpected, []catalog.Key{inside, outside}) || baseline.InventoryHash == empty.InventoryHash {
		t.Fatal("empty checklist treated as absent")
	}
	mismatch := seal(snapshot([]catalog.Key{inside, unknown}))
	if mismatch.Complete || !slices.Equal(mismatch.Discovery.Missing, []catalog.Key{unknown}) ||
		!slices.Equal(mismatch.Discovery.Unexpected, []catalog.Key{outside}) ||
		!slices.Contains(mismatch.Discovery.Environment.Unverified, "database_coverage") {
		t.Fatal("missing or unexpected database objects lost")
	}
	full := seal(snapshot([]catalog.Key{outside, inside}))
	reordered := snapshot([]catalog.Key{inside, outside})
	slices.Reverse(reordered.Discovery.Database)
	if !full.Complete || full.InventoryHash != seal(reordered).InventoryHash || len(full.Objects) != 1 ||
		full.Discovery.Environment.Tables != 1 || full.Discovery.Environment.Views != 1 ||
		slices.Contains(full.Discovery.Environment.Unverified, "independent_database_checklist") {
		t.Fatal("selection or discovery order changed the database coverage")
	}
	for _, edit := range []func(*catalog.Inventory){
		func(i *catalog.Inventory) { i.Discovery.Database = []catalog.Key{outside} },
		func(i *catalog.Inventory) { i.Discovery.Database = append(i.Discovery.Database, inside) },
		func(i *catalog.Inventory) { i.Discovery.Environment.Views = 0 },
		func(i *catalog.Inventory) { i.Discovery.Environment.Unverified = []string{} },
		func(i *catalog.Inventory) { i.Discovery.Missing = []catalog.Key{unknown} },
		func(i *catalog.Inventory) { i.Discovery.Expected = []catalog.Key{} },
		func(i *catalog.Inventory) { i.Objects = []catalog.Object{} },
		func(i *catalog.Inventory) { i.FormatVersion = 1 },
		func(i *catalog.Inventory) { i.Discovery = nil },
	} {
		inv := seal(snapshot([]catalog.Key{inside, outside}))
		edit(&inv)
		inv.InventoryHash, _ = artifact.Hash(inv.Snapshot)
		if _, err := read(inv); err == nil {
			t.Fatal("accepted inconsistent self-hashed inventory")
		}
	}
}
