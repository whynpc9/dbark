package deploy

import (
	"errors"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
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

func TestTriggerNeedsAnIndependentDataDeferral(t *testing.T) {
	cfg, err := config.Load("../../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := profile.Read("../../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	src := catalog.Source{Kind: "sqlserver", ServerFingerprint: "instance", Database: "db", ProductVersion: "16", Schemas: cfg.Source.Schemas}
	host := catalog.Object{Kind: "table", Name: "t", Schema: "dbo", Structure: catalog.Structure{
		Columns:    []catalog.Column{{Ordinal: 1, Name: "id", Type: "int", MaxBytes: 4, Precision: 10}},
		PrimaryKey: []string{"id"}, Features: []string{"dependent_object"}}}
	log := host
	log.Name, log.Features = "audit", nil
	parent, side := host.Key().ID(src), log.Key().ID(src)
	tr := catalog.Object{Kind: "sql_trigger", Name: "on_insert", Schema: "dbo", Parent: host.Name, DefinitionDigest: digest("definition"),
		Structure: catalog.Structure{Dependencies: []catalog.Dependency{{Kind: "parent", ObjectID: parent}, {Kind: "expression", ObjectID: side}, {Kind: catalog.TriggerTransition}}}}
	id := tr.Key().ID(src)
	inv, err := catalog.Seal(catalog.Snapshot{Source: src, Objects: []catalog.Object{host, log, tr}})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Policy.Exclusions = []config.Exclusion{{ObjectID: id, Reason: "separate review", Approval: config.Approval{Ref: "DB-39"}}}
	draft, err := plan.Build(inv, cfg, r)
	if err != nil || draft.Executable {
		t.Fatal("missing data review", err)
	}
	at := slices.IndexFunc(draft.Objects, func(o plan.Entry) bool { return o.StableID == id })
	cfg.Policy.Exclusions[0].Hash = draft.Objects[at].Exclusion.Hash
	prepare := func() (Contract, plan.Plan) {
		p, err := plan.Build(inv, cfg, r)
		if err != nil || !p.Executable || !p.TriggerDeferred(id, parent) {
			t.Fatal("approved data plan", err, p.Blockers)
		}
		c, _, _ := contracts()
		c.PlanHash, c.ProfileHash, c.Namespace = p.PlanHash, p.Target.ProfileID, p.Target.Namespace
		c.Units, c.Objects = c.Units[:1], c.Objects[:1]
		u := &c.Units[0]
		u.StableID, u.Kind, u.Name, u.Needs = id, inventory.Trigger, tr.Name, []string{}
		u.Trigger = &difftest.TriggerEvidence{TableID: parent, Tables: []string{parent, side}, SettingsHash: digest("settings"), Timing: "after", Level: "statement", Events: []string{"insert"}}
		c.Objects[0].Kind, c.Objects[0].StableID = u.Kind, id
		return c, p
	}
	c, p := prepare()
	if _, err := Build(c, p); err != nil {
		t.Fatal("valid approval rejected", err)
	}
	t.Run("sampled data rehearsal cannot authorize deployment", func(t *testing.T) {
		// Use the real approved exclusions and recompute the entire data
		// plan. An invalid plan or a stale hash would not test the gate.
		rehearsal := cfg
		rehearsal.Verification.Level = "sampled"
		sample, err := plan.Build(inv, rehearsal, r)
		if err != nil || !sample.Executable || sample.PlanHash == p.PlanHash || sample.Verification.Level != "sampled" ||
			!sample.TriggerDeferred(id, parent) {
			t.Fatal("sampled data rehearsal unexpectedly blocked", err)
		}
		if _, err := sample.Embedded(sample.PlanHash); err != nil {
			t.Fatal("invalid embedded data plan", err)
		}
		if q, err := sample.Rebuild(inv, rehearsal, r); err != nil || q.PlanHash != sample.PlanHash {
			t.Fatal("sampled data approval cannot be replayed", err)
		}
		release := c
		release.PlanHash = sample.PlanHash
		if _, err := Build(release, sample); err == nil {
			t.Fatal("sampled data was mistaken for a full verification")
		}
	})
	for name, mutate := range map[string]func(*Contract, *plan.Plan){
		"missing data deferral":        func(_ *Contract, p *plan.Plan) { p.DeferredTriggers = nil },
		"incomplete deferral":          func(_ *Contract, p *plan.Plan) { p.DeferredTriggers.Items = nil },
		"approval drift":               func(_ *Contract, p *plan.Plan) { p.Policy.Exclusions[0].Reason = "modified" },
		"parent changed":               func(_ *Contract, p *plan.Plan) { p.DeferredTriggers.Items[0].ParentFingerprint = digest("changed") },
		"missing program evidence":     func(c *Contract, _ *plan.Plan) { c.Units[0].Trigger = nil },
		"another host":                 func(c *Contract, _ *plan.Plan) { c.Units[0].Trigger.TableID = side },
		"missing physical side effect": func(c *Contract, _ *plan.Plan) { c.Units[0].Trigger.Tables = []string{parent} },
		"unknown settings":             func(c *Contract, _ *plan.Plan) { c.Units[0].Trigger.SettingsHash = "" },
		"wrong event":                  func(c *Contract, _ *plan.Plan) { c.Units[0].Trigger.Events = []string{"truncate"} },
		"another timing":               func(c *Contract, _ *plan.Plan) { c.Units[0].Trigger.Timing = "instead_of" },
		"another route":                func(c *Contract, _ *plan.Plan) { c.Units[0].Trigger.FunctionID = digest("foreign") },
		"compiled only": func(c *Contract, _ *plan.Plan) {
			u := &c.Units[0]
			u.Conditions.Mode = disposition.CompiledOnly
			u.Conditions.Warning = disposition.Untested
			u.Conditions.Decisions = []string{digest("individual")}
			c.Objects[0].Mode, c.Objects[0].Warning = u.Conditions.Mode, u.Conditions.Warning
		},
		"approved difference": func(c *Contract, _ *plan.Plan) {
			u := &c.Units[0]
			u.Conditions.Differences = []string{"trigger_granularity"}
			u.Conditions.Decisions = []string{digest("individual")}
			c.Objects[0].Differences = u.Conditions.Differences
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, p := prepare()
			mutate(&c, &p)
			p.PlanHash, _ = p.Hash()
			c.PlanHash = p.PlanHash
			if _, err := Build(c, p); err == nil {
				t.Fatal("accepted modified release")
			}
		})
	}
}
