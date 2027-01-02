package plan_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// The same host needs a verified function before data movement and a
// separately reviewed trigger exclusion. Neither approval supplies the other.
func TestPrerequisiteWithDeferredTrigger(t *testing.T) {
	for _, kind := range []string{"table", "view"} {
		t.Run(kind, func(t *testing.T) {
			table, fn := basicTable("t"), scalar("safe")
			host, other := table, checkCall(fn)
			if kind == "view" {
				other = table
				host = viewObject("v", "SELECT dbo.safe(i) AS i FROM dbo.t", table, fn)
				def := sqlsyntax.FreezeViewCalls(sqlsyntax.Source{Dialect: sqlsyntax.SQLServer, SQL: "CREATE VIEW dbo.v AS SELECT dbo.safe(i) AS i FROM dbo.t"})
				host.View = &def
			}
			host.Features = []string{"dependent_object"}
			tr := deferredTrigger(host)
			tr.Dependencies = append(tr.Dependencies, catalog.Dependency{Kind: catalog.TriggerTransition})
			f := draftPrereq(t, host, fn, other, tr)
			tid, hid := viewID(tr), viewID(host)
			if f.base.Executable || !f.base.TriggerDeferred(tid, hid) || len(f.base.DeferredTriggers.Items) != 1 {
				t.Fatal("a trigger deferral must not release a blocked function call")
			}
			p, err := f.build()
			if err != nil || !p.Executable || p.Prerequisites == nil || len(p.Prerequisites.Units) != 1 ||
				p.Prerequisites.Units[0].StableID != viewID(fn) || p.Prerequisites.BasePlanHash != f.base.PlanHash ||
				!p.TriggerDeferred(tid, hid) || !slices.Equal(p.DeferredTriggers.Items, f.base.DeferredTriggers.Items) {
				t.Fatal("missing independent approvals", err)
			}
			if _, err := p.Embedded(p.PlanHash); err != nil {
				t.Fatal("valid combined package", err)
			}
			if q, err := p.Rebuild(f.inv, f.cfg, f.r); err != nil || q.PlanHash != p.PlanHash || !q.TriggerDeferred(tid, hid) {
				t.Fatal("cannot reproduce the combined scope", err)
			}
			rejectRehashedPrerequisiteChanges(t, f, p)
			t.Run("draft_removed_deferral", func(t *testing.T) {
				draft := f.base
				draft.DeferredTriggers = nil
				hash, err := draft.Hash()
				if err != nil {
					t.Fatal(err)
				}
				draft.PlanHash = hash
				if _, err := draft.Rebuild(f.inv, f.cfg, f.r); err == nil {
					t.Fatal("missing draft deferrals selected historical behavior")
				}
			})
			t.Run("foreign_base", func(t *testing.T) {
				bad := f
				bad.spec.BasePlanHash = p.PlanHash
				if _, err := bad.build(); err == nil {
					t.Fatal("self-authorized package base")
				}
			})
			t.Run("sampled", func(t *testing.T) {
				bad := f
				bad.cfg.Verification.Level = "sampled"
				draft, err := plan.Build(bad.inv, bad.cfg, bad.r)
				if err != nil || !draft.TriggerDeferred(tid, hid) || draft.Executable {
					t.Fatal("lost the trigger deferral in the sample draft", err)
				}
				bad.spec.BasePlanHash = draft.PlanHash
				if _, err := bad.build(); err == nil {
					t.Fatal("sampled rehearsal authorized prerequisite DDL")
				}
			})
			for _, route := range [][2]string{{"sqlserver", "kingbasees"}, {"sqlserver", "oceanbase_mysql"}, {"postgresql", "dm8"}} {
				t.Run(route[0]+"_"+route[1], func(t *testing.T) {
					bad := f
					bad.cfg.Source.Kind, bad.cfg.Target.Kind = route[0], route[1]
					if _, err := bad.build(); err == nil {
						t.Fatal("cross-route prerequisite attached")
					}
					q := p
					q.Source.Kind, q.Target.Kind = route[0], route[1]
					if q.TriggerDeferred(tid, hid) {
						t.Fatal("cross-route trigger deferral")
					}
					if _, err := q.PrerequisiteIDs(); err == nil {
						t.Fatal("cross-route function approval")
					}
				})
			}
			for _, object := range []string{tid, viewID(fn)} {
				bad := f
				bad.cfg.Policy.Exclusions = slices.Clone(f.cfg.Policy.Exclusions)
				for i := range bad.cfg.Policy.Exclusions {
					e := &bad.cfg.Policy.Exclusions[i]
					if e.ObjectID == object {
						e.Hash = artifact.SHA256([]byte("another approval"))
					}
				}
				if _, err := bad.build(); err == nil {
					t.Fatal("stale exclusion still authorized the package")
				}
				draft, err := plan.Build(bad.inv, bad.cfg, bad.r)
				if err != nil || draft.Executable || object == tid && draft.TriggerDeferred(tid, hid) {
					t.Fatal("missing exclusion not blocked", err)
				}
				bad.spec.BasePlanHash = draft.PlanHash
				if q, err := bad.build(); err == nil && q.Executable {
					t.Fatal("new package replaced a missing exclusion")
				}
			}
		})
	}
}

func rejectRehashedPrerequisiteChanges(t *testing.T, f prereqCase, p plan.Plan) {
	t.Helper()
	changed := artifact.SHA256([]byte("changed approval"))
	for name, mutate := range map[string]func(*plan.Plan){
		"removed_deferral":         func(q *plan.Plan) { q.DeferredTriggers = nil },
		"wrong_host":               func(q *plan.Plan) { q.DeferredTriggers.Items[0].ParentID = changed },
		"wrong_fingerprint":        func(q *plan.Plan) { q.DeferredTriggers.Items[0].ParentFingerprint = changed },
		"wrong_trigger_definition": func(q *plan.Plan) { q.DeferredTriggers.Items[0].DefinitionDigest = changed },
		"wrong_trigger_approval":   func(q *plan.Plan) { q.DeferredTriggers.Items[0].ExclusionHash = changed },
		"missing_package":          func(q *plan.Plan) { q.Prerequisites = nil },
		"wrong_function_approval":  func(q *plan.Plan) { q.Prerequisites.Units[0].ApprovalHash = changed },
		"wrong_base":               func(q *plan.Plan) { q.Prerequisites.BasePlanHash = changed },
		"wrong_package":            func(q *plan.Plan) { q.Prerequisites.Hash = changed },
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(p)
			var q plan.Plan
			if err != nil || json.Unmarshal(raw, &q) != nil {
				t.Fatal("plan round trip")
			}
			mutate(&q)
			q.PlanHash, err = q.Hash()
			if err != nil || q.PlanHash == p.PlanHash {
				t.Fatal("input omitted from plan hash", err)
			}
			if _, err := q.Embedded(q.PlanHash); err == nil {
				t.Fatal("accepted a rehashed change")
			}
			if _, err := q.Rebuild(f.inv, f.cfg, f.r); err == nil {
				t.Fatal("rebuild accepted stale evidence")
			}
		})
	}
}
