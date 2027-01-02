package verify

import (
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/bundle"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/disposition"
)

func TestPrerequisiteVerificationScope(t *testing.T) {
	p := plan.Plan{}
	if !matchedPrerequisites(p, Inventory{}) || matchedPrerequisites(p, Inventory{Prerequisites: map[string]int64{"f": 1}}) {
		t.Fatal("unexpected function in data-only scope")
	}
	g := disposition.Conditions{Mode: disposition.Tested, Catalog: disposition.CatalogVersion, Decisions: []string{}, Differences: []string{}}
	p.FormatVersion = plan.PrereqVersion
	p.Prerequisites = &bundle.Prerequisites{Specification: bundle.Specification{RunID: "programs", Units: []bundle.Function{
		{StableID: "f", ReviewHash: "review-f", Conditions: g},
		{StableID: "g", ReviewHash: "review-g", Conditions: g},
	}}, Hash: "hash"}
	u := &p.Prerequisites.Units[0]
	u.Conditions.Differences = []string{disposition.Novel}
	u.Conditions.Decisions = []string{strings.Repeat("c", 64)}
	for _, got := range []map[string]int64{nil, {"f": 1}, {"g": 1, "f": 1}, {"g": 2, "f": 0}, {"f": 1, "h": 2}, {"g": 2, "f": 1, "h": 3}} {
		if matchedPrerequisites(p, Inventory{Prerequisites: got}) {
			t.Fatal("unaccounted functions", got)
		}
	}
	if !matchedPrerequisites(p, Inventory{Prerequisites: map[string]int64{"f": 1, "g": 2}}) {
		t.Fatal("missing valid inventory")
	}
	r := newReport(load.Run{}, p, capture.Manifest{}).public([]byte("test"))
	if !r.compatibleWith(p) || r.Prerequisites.Objects[0].Final != deploy.Blocked {
		t.Fatal("initial readiness")
	}
	r.ReadyForCutover = true
	if r.compatibleWith(p) {
		t.Fatal("premature verification")
	}
	r.Prerequisites = prerequisiteChecklist(p, true)
	if !r.compatibleWith(p) || r.Prerequisites.Objects[1].Final != deploy.Verified || r.Prerequisites.CompiledOnly == nil ||
		len(r.Prerequisites.CompiledOnly) != 0 || r.Prerequisites.Objects[1].Mode != disposition.Tested || r.Prerequisites.Objects[1].CatalogVersion != disposition.CatalogVersion {
		t.Fatal("missing receipt")
	}
	if !slices.Equal(r.Prerequisites.Objects[0].Differences, []string{disposition.Novel}) {
		t.Fatal("verified checklist lost an approved difference")
	}
	r.Prerequisites.Objects[0].Differences = []string{}
	if r.compatibleWith(p) {
		t.Fatal("silently omitted an approved difference")
	}
	r.Prerequisites = prerequisiteChecklist(p, true)
	r.Prerequisites.ProgRunID = "foreign"
	if r.compatibleWith(p) {
		t.Fatal("checklist from a different program run")
	}
	r.Prerequisites = nil
	r.FormatVersion = FormatVersion
	if r.compatibleWith(p) {
		t.Fatal("downgraded report")
	}
}
