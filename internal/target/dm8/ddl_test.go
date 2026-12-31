//go:build dm8

package dm8

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
)

func TestControlJournalCannotCrossRunsOrSkipAnObject(t *testing.T) {
	dir := t.TempDir()
	id := load.Identity{RunID: "first"}
	j, err := readBootstrap(dir, id)
	if !errors.Is(err, os.ErrNotExist) || len(j.Steps) != len(controls) {
		t.Fatal(err)
	}
	save := func() {
		j.Hash = j.digest()
		if err := artifact.ReplaceJSON(filepath.Join(dir, "bootstrap.json"), j); err != nil {
			t.Fatal(err)
		}
	}
	j.Steps[0].PhysicalID = 22
	j.Confirmed = 1
	save()
	if _, err := readBootstrap(dir, id); err != nil {
		t.Fatal(err)
	}
	if _, err := readBootstrap(dir, load.Identity{RunID: "other"}); err == nil {
		t.Fatal("accepted another run's controls")
	}
	j.Steps[2].PhysicalID = 24
	save()
	if _, err := readBootstrap(dir, id); err == nil {
		t.Fatal("accepted out-of-order control creation")
	}
	j.Steps[2].PhysicalID = 0
	j.Steps[1].ExpectedHash = j.Steps[0].ExpectedHash
	save()
	if _, err := readBootstrap(dir, id); err == nil {
		t.Fatal("accepted a different control definition")
	}
}

func TestPublicationRequiresContinuousPhysicalIdentity(t *testing.T) {
	d := creation{name: "final", private: "private"}
	temp, final := located{"private", 33}, located{"final", 33}
	for _, test := range []struct {
		name      string
		found     []located
		id        int64
		published bool
		want      ddlOutcome
	}{
		{"before_create", nil, 0, false, absent},
		{"unowned_final", []located{final}, 0, false, conflicting},
		{"before_anchor", []located{temp}, 0, false, expected},
		{"before_rename", []located{temp}, 33, false, expected},
		{"rename_lost_reply", []located{final}, 33, false, expected},
		{"confirmed", []located{final}, 33, true, expected},
		{"both", []located{temp, final}, 33, false, conflicting},
		{"dropped_after_anchor", nil, 33, false, conflicting},
		{"wrong_private", []located{temp}, 34, false, conflicting},
		{"replacement", []located{final}, 34, true, conflicting},
		{"unpublished_again", []located{temp}, 33, true, conflicting},
		{"missing_id", []located{final}, 0, true, conflicting},
		{"no_physical_proof", []located{{"private", 0}}, 0, false, conflicting},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := d.classify(test.found, test.id, test.published); got != test.want {
				t.Fatal(got)
			}
		})
	}
}

func TestStageOnlyReplacesTheDeclaredObject(t *testing.T) {
	m := migration{id: load.DestinationID{Namespace: `A"B`}, owner: load.Identity{RunID: "first"}}
	ddl := `CREATE TABLE "A""B"."x""y" ("x""y" VARCHAR(10) DEFAULT 'x"y')`
	d, err := m.creation("TABLE", `x"y`, "table", ddl)
	if err != nil || !strings.HasSuffix(d.create, ` ("x""y" VARCHAR(10) DEFAULT 'x"y')`) ||
		d.rename != `ALTER TABLE "`+d.private+`" RENAME TO "x""y"` {
		t.Fatal(d, err)
	}
	if _, err := m.creation("TABLE", "other", "table", ddl); err == nil {
		t.Fatal("accepted mismatched DDL")
	}
	m.owner.RunID = "second"
	other, err := m.creation("TABLE", `x"y`, "table", ddl)
	if err != nil || d.private == other.private {
		t.Fatal("reused another run's private name")
	}
}

func TestPreparationAcceptsOnlyConsecutiveObjects(t *testing.T) {
	first := initialStep{creation: creation{kind: "TABLE", id: "t1", name: "ONE", private: "PRIVATE_ONE"}, physical: 14, published: true}
	second := initialStep{creation: creation{kind: "TABLE", id: "t2", name: "TWO", private: "PRIVATE_TWO"}}
	steps := []initialStep{first, second}
	table := func(name string) objectKey { return objectKey{"TABLE", name} }
	for _, tc := range []struct {
		name              string
		objects           map[objectKey]int64
		fresh, sealed, ok bool
	}{
		{"complete_prefix", map[objectKey]int64{table("ONE"): 14}, false, false, true},
		{"staged_second", map[objectKey]int64{table("ONE"): 14, table("PRIVATE_TWO"): 15}, false, false, true},
		{"extra", map[objectKey]int64{table("ONE"): 14, table("OTHER"): 23}, false, false, false},
		{"unowned_second", map[objectKey]int64{table("ONE"): 14, table("TWO"): 15}, false, false, false},
		{"pre_existing", map[objectKey]int64{table("ONE"): 14}, true, false, false},
		{"incomplete_at_activation", map[objectKey]int64{table("ONE"): 14}, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := matchPrefix(tc.objects, steps, tc.fresh, tc.sealed)
			if (err == nil) != tc.ok {
				t.Fatal(err)
			}
		})
	}
	first.published = false
	first.physical = 0
	if _, err := matchPrefix(map[objectKey]int64{table("PRIVATE_TWO"): 15}, []initialStep{first, second}, false, false); err == nil {
		t.Fatal("adopted a later step before the first was published")
	}
}
