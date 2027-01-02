package plan_test

import (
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
	"github.com/whynpc9/dbark/internal/structure"
)

func deferredTrigger(host catalog.Object) catalog.Object {
	return catalog.Object{Schema: host.Schema, Kind: "sql_trigger", Name: "tr", Parent: host.Name, DefinitionDigest: artifact.SHA256([]byte("trigger body")),
		Structure: catalog.Structure{Dependencies: []catalog.Dependency{{Kind: "parent", ObjectID: viewID(host)}}}}
}

func deferredPlan(t *testing.T, objects []catalog.Object, exclude ...string) plan.Plan {
	t.Helper()
	draft := build(t, objects, measuredViews)
	var list []config.Exclusion
	for _, name := range exclude {
		list = append(list, config.Exclusion{ObjectID: find(t, draft, name).StableID, Reason: "review in the program phase", Approval: config.Approval{Ref: "DB-39"}})
	}
	apply := func(c *config.Config, r *profile.Report) {
		measuredViews(c, r)
		c.Policy.Exclusions = slices.Clone(list)
	}
	p := build(t, objects, apply)
	if p.Executable || p.DeferredTriggers != nil {
		t.Fatal("unapproved program exclusion")
	}
	for i, name := range exclude {
		list[i].Hash = find(t, p, name).Exclusion.Hash
	}
	return build(t, objects, apply)
}

func TestTriggerDataPhaseDeferral(t *testing.T) {
	for _, kind := range []string{"table", "view"} {
		t.Run(kind, func(t *testing.T) {
			table := basicTable("t")
			host := table
			var all []catalog.Object
			if kind == "view" {
				host = viewObject("projection", "SELECT i FROM dbo.t", table)
				all = append(all, table)
			}
			host.Features = []string{"dependent_object"}
			tr := deferredTrigger(host)
			objects := append(all, host, tr)
			p := deferredPlan(t, objects, "tr")
			if !p.Executable || !p.TriggerDeferred(viewID(tr), viewID(host)) || len(p.DeferredTriggers.Items) != 1 || len(p.Tables()) != 1 ||
				!slices.Contains(find(t, p, host.Name).Features, "dependent_object") {
				t.Fatal("missing exact deferral", find(t, p, host.Name).Reasons, p.Blockers)
			}
			ddl, err := p.DDL()
			if err != nil || strings.Contains(string(ddl), "TRIGGER") || !strings.Contains(string(ddl), "CREATE TABLE") {
				t.Fatal("data DDL includes trigger")
			}
			dir := filepath.Join(t.TempDir(), "approved")
			if err := p.Publish(dir); err != nil {
				t.Fatal(err)
			}
			saved, err := plan.Read(filepath.Join(dir, "plan.json"), p.PlanHash)
			if err != nil {
				t.Fatal("published proof", err)
			}
			if _, err := saved.Embedded(p.PlanHash); err != nil {
				t.Fatal("embedded proof", err)
			}
			cfg, err := config.Load("../../examples/migration.yaml")
			if err != nil {
				t.Fatal(err)
			}
			cfg.Policy = p.Policy
			r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
			if err != nil {
				t.Fatal(err)
			}
			measuredViews(&cfg, &r)
			inv, err := catalog.Seal(catalog.Snapshot{Source: p.Source, Objects: objects})
			if err != nil {
				t.Fatal(err)
			}
			if rebuilt, err := p.Rebuild(inv, cfg, r); err != nil || rebuilt.PlanHash != p.PlanHash {
				t.Fatal("rebuild", err)
			}
			for _, mutate := range []func(*plan.Plan){
				func(q *plan.Plan) { q.DeferredTriggers = nil },
				func(q *plan.Plan) { q.DeferredTriggers.FormatVersion++ },
				func(q *plan.Plan) { q.DeferredTriggers.Items = nil },
				func(q *plan.Plan) { q.DeferredTriggers.Items[0].ParentID = viewID(tr) },
				func(q *plan.Plan) { q.DeferredTriggers.Items[0].ExclusionHash = artifact.SHA256(nil) },
				func(q *plan.Plan) { q.DeferredTriggers.Items[0].ParentFingerprint = artifact.SHA256(nil) },
				func(q *plan.Plan) { q.DeferredTriggers.Items[0].DefinitionDigest = artifact.SHA256(nil) },
				func(q *plan.Plan) { q.Policy.Exclusions[0].Reason = "different" },
				func(q *plan.Plan) {
					q.Objects = slices.DeleteFunc(q.Objects, func(o plan.Entry) bool { return o.Name == "tr" })
				},
				func(q *plan.Plan) {
					for i := range q.Objects {
						if q.Objects[i].Name == "tr" {
							q.Objects[i].Parent = "other"
						}
					}
				},
				func(q *plan.Plan) {
					for i := range q.Objects {
						if q.Objects[i].Name == host.Name {
							q.Objects[i].Columns[0].Name = "other"
						}
					}
				},
			} {
				var altered plan.Plan
				raw, _ := json.Marshal(p)
				if json.Unmarshal(raw, &altered) != nil {
					t.Fatal("copy")
				}
				mutate(&altered)
				altered.PlanHash, _ = altered.Hash()
				if _, err := altered.Embedded(altered.PlanHash); err == nil {
					t.Fatal("rehashed false deferral")
				}
			}
			objects[len(objects)-1].DefinitionDigest = artifact.SHA256([]byte("changed"))
			inv, err = catalog.Seal(catalog.Snapshot{Source: p.Source, Objects: objects})
			if err != nil {
				t.Fatal(err)
			}
			if q, err := p.Rebuild(inv, cfg, r); err == nil && q.Executable {
				t.Fatal("definition drift")
			}
		})
	}
}

func TestTriggerDeferralCannotCoverAnotherMember(t *testing.T) {
	host := basicTable("t")
	host.Features = []string{"dependent_object"}
	tr := deferredTrigger(host)
	for _, bad := range []func(*catalog.Object){
		func(o *catalog.Object) { o.Dependencies = nil },
		func(o *catalog.Object) { o.Dependencies[0].ObjectID = "unresolved" },
		func(o *catalog.Object) { o.Dependencies[0].TargetColumn = 1 },
		func(o *catalog.Object) { o.DefinitionDigest = "" },
		func(o *catalog.Object) { o.Features = []string{"encrypted_definition"} },
		func(o *catalog.Object) { o.Kind = "clr_trigger" },
		func(o *catalog.Object) {
			o.Dependencies = append(o.Dependencies, catalog.Dependency{Kind: "expression"})
		},
	} {
		other := deferredTrigger(host)
		bad(&other)
		if p := deferredPlan(t, []catalog.Object{host, other}, "tr"); p.Executable || p.DeferredTriggers != nil {
			t.Error("invalid trigger deferred")
		}
	}
	constraint := related("unsupported", structure.Rule{Kind: structure.Check, Rejected: "not translatable"})
	unknown := catalog.Object{Schema: "dbo", Parent: "t", Kind: "unknown", Name: "unsupported"}
	for _, o := range []catalog.Object{constraint, unknown} {
		if p := deferredPlan(t, []catalog.Object{host, tr, o}, "tr", "unsupported"); p.Executable || p.DeferredTriggers != nil || !slices.Contains(find(t, p, "t").Reasons, "unsupported_or_excluded_member") {
			t.Error("ignored another excluded child")
		}
	}
}
