package deploy

import (
	"errors"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"slices"
	"testing"
)

func TestTriggerScheduleAfterAllOtherWaves(t *testing.T) {
	u := func(id, kind string, needs ...string) Unit { return Unit{StableID: id, Kind: kind, Needs: needs} }
	const fn, pr, tr = inventory.ScalarFunction, inventory.Procedure, inventory.Trigger
	chain := []Unit{u("a", fn), u("b", fn, "a"), u("c", pr, "b"), u("f", fn), u("t", tr, "f")}
	check := func(units []Unit, want ...string) {
		t.Helper()
		for range 2 {
			got, err := schedule(units)
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("order %v, want %v, err %v", got, want, err)
			}
			slices.Reverse(units)
		}
	}
	check(chain, "a", "f", "b", "c", "t")
	check(append(slices.Clone(chain), u("e", tr, "t"), u("g", tr), u("z", fn, "a"), u("d", pr, "a"), u("0", pr)),
		"a", "f", "0", "b", "z", "d", "c", "g", "t", "e")
	for name, units := range map[string][]Unit{
		"early caller":   {u("a", fn, "t"), u("t", tr)},
		"late procedure": {u("p", pr, "t"), u("t", tr)},
		"cycle":          {u("a", fn), u("t", tr, "x"), u("x", tr, "t")},
		"self cycle":     {u("t", tr, "t")},
		"missing":        {u("t", tr, "unapproved")},
		"duplicate":      {u("t", tr), u("t", tr)},
	} {
		if got, err := schedule(units); !errors.Is(err, ErrDependency) || got != nil {
			t.Error(name, got, err)
		}
	}
}
