package verify

import (
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
)

func TestViewGradeRevokedAcrossChangedDependencies(t *testing.T) {
	p := plan.Plan{Contract: plan.Contract{FormatVersion: plan.ViewVersion}}
	p.Objects = append(p.Objects, plan.Entry{Object: catalog.Object{StableID: "base", Kind: "table"}, Decision: plan.Auto})
	before := Inventory{ExactScope: true, Tables: []TargetShape{{PhysicalID: 1, Matches: true}}}
	for i, name := range []string{"projected", "joined", "constant"} {
		var deps []string
		if i < 2 {
			deps = []string{p.Objects[i].StableID}
		}
		p.Objects = append(p.Objects, plan.Entry{
			Object: catalog.Object{StableID: name, Kind: "view"}, Decision: plan.Auto,
			Conversion: &plan.ViewPlan{Dependencies: deps, Supported: true},
		})
		p.ViewOrder = append(p.ViewOrder, name)
		before.Views = append(before.Views, ViewShape{ID: name, PhysicalID: int64(i + 2), Matches: true})
	}
	for _, mode := range []string{"base", "projected"} {
		t.Run(mode, func(t *testing.T) {
			r := Report{Coverage: Coverage{ExactTargetScope: true}, Views: ViewStatus{Compiled: "passed", ResultValidated: "passed"}}
			for _, s := range before.Views {
				r.Views.Objects = append(r.Views.Objects, ViewResult{ID: s.ID, Grade: "result_validated"})
			}
			after := before
			if mode == "base" {
				after.Tables = []TargetShape{{PhysicalID: 7, Matches: true}}
			} else {
				after.Views = append([]ViewShape(nil), before.Views...)
				after.Views[0].PhysicalID = 7
			}
			r.recheckViews(p, before, after)
			if r.Views.Compiled != "failed" || r.Views.ResultValidated != "failed" || r.Coverage.ExactTargetScope || len(r.Unverified) != 2 {
				t.Fatal("inconsistent coverage", r)
			}
			for i, result := range r.Views.Objects {
				if i < 2 && (result.Grade != "unverified" || result.Problem == "") || i == 2 && (result.Grade != "result_validated" || result.Problem != "") {
					t.Fatal("inconsistent object grade", result)
				}
			}
		})
	}
}
