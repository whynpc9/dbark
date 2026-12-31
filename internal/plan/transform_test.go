package plan_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

func TestColumnLossRequiresSeparateApproval(t *testing.T) {
	o := basicTable("events")
	// Catalog ordinals can contain holes after a column has been dropped.
	o.Columns = append(o.Columns, catalog.Column{Ordinal: 3, Name: "tm", Type: "time", Scale: 7},
		catalog.Column{Ordinal: 4, Name: "z", Type: "datetimeoffset", Scale: 7},
		catalog.Column{Ordinal: 6, Name: "other", Type: "time", Scale: 7})
	objects := []catalog.Object{o}
	exact := build(t, objects, nil)
	id := exact.Objects[0].StableID
	requests := []config.Transformation{
		{TableID: id, Column: 3, Rule: "time_truncate_microseconds_v1", ApprovalRef: "CHG-17"},
		{TableID: id, Column: 4, Rule: "datetimeoffset_to_utc_v1", ApprovalRef: "CHG-18"},
	}
	var behavior string
	makePlan := func(edit func(*config.Config, *profile.Report)) plan.Plan {
		return build(t, objects, func(c *config.Config, r *profile.Report) {
			c.Policy.Transformations = slices.Clone(requests)
			if behavior != "" {
				c.Policy.TypeApprovals = []string{behavior}
			}
			if edit != nil {
				edit(c, r)
			}
		})
	}
	draft := makePlan(nil)
	entry := draft.Objects[0]
	if draft.Executable || draft.PlanHash == exact.PlanHash || entry.Decision != plan.OverrideRequired ||
		!slices.Contains(entry.Reasons, "transformation_approval_required") || entry.Mappings[3].Transform != nil {
		t.Fatal("unexpected scope or executable draft")
	}
	for i := range requests {
		tr := entry.Mappings[i+1].Transform
		if tr == nil || tr.Approved || tr.Rule != requests[i].Rule || tr.Impact == "" || tr.LossType == "" ||
			tr.ApprovalRef != requests[i].ApprovalRef || len(tr.ApprovalHash) != 64 {
			t.Fatalf("missing review details for rule %d", i)
		}
	}
	behavior = entry.TypeApprovalHash
	if q := makePlan(nil); q.Executable || q.Objects[0].Mappings[1].Decision != plan.OverrideRequired {
		t.Fatal("type approval alone authorized loss")
	}
	for i := range requests {
		requests[i].ApprovalHash = entry.Mappings[i+1].Transform.ApprovalHash
	}
	p := makePlan(nil)
	if !p.Executable || p.PlanHash == draft.PlanHash || !p.Objects[0].Mappings[1].Transform.Approved ||
		p.Objects[0].Mappings[1].LossPolicy != "approved_transform" || p.Objects[0].Mappings[3].LossPolicy != "exact_only" {
		t.Fatal("explicit approvals were not bound to the planned columns")
	}
	reordered := makePlan(func(c *config.Config, _ *profile.Report) { slices.Reverse(c.Policy.Transformations) })
	if reordered.PlanHash != p.PlanHash {
		t.Fatal("request order changed plan identity")
	}
	unverified := makePlan(func(_ *config.Config, r *profile.Report) { delete(r.Evidence.Observations, "checked_projection") })
	if unverified.Executable || !slices.Contains(unverified.Target.Missing, "checked_projection") {
		t.Fatal("transformation permitted without measured readback")
	}
	for name, edit := range map[string]func(*config.Config, *profile.Report){
		"no behavior approval": func(c *config.Config, _ *profile.Report) { c.Policy.TypeApprovals = nil },
		"wrong column":         func(c *config.Config, _ *profile.Report) { c.Policy.Transformations[0].Column = 6 },
		"missing column":       func(c *config.Config, _ *profile.Report) { c.Policy.Transformations[0].Column = 2 },
		"wrong table": func(c *config.Config, _ *profile.Report) {
			c.Policy.Transformations[0].TableID = strings.Repeat("a", 64)
		},
		"wrong hash": func(c *config.Config, _ *profile.Report) {
			c.Policy.Transformations[0].ApprovalHash = requests[1].ApprovalHash
		},
		"unknown rule":    func(c *config.Config, _ *profile.Report) { c.Policy.Transformations[0].Rule = "unknown" },
		"key":             func(c *config.Config, _ *profile.Report) { c.Policy.Transformations[0].Column = 1 },
		"wrong domain":    func(c *config.Config, _ *profile.Report) { c.Policy.Transformations[0].Rule = requests[1].Rule },
		"review changed":  func(c *config.Config, _ *profile.Report) { c.Policy.Transformations[0].ApprovalRef = "CHG-21" },
		"target changed":  func(c *config.Config, _ *profile.Report) { c.Target.Namespace = "NEW_DEST" },
		"profile changed": func(_ *config.Config, r *profile.Report) { r.Profile.ID = "changed" },
	} {
		t.Run(name, func(t *testing.T) {
			q := makePlan(edit)
			if q.Executable || q.PlanHash == p.PlanHash {
				t.Fatal("stale or incomplete approval accepted")
			}
			if err := q.Publish(filepath.Join(t.TempDir(), "review")); err != nil {
				t.Fatal("blocked plan must be reviewable", err)
			}
		})
	}
	dir := filepath.Join(t.TempDir(), "approved")
	if err := p.Publish(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Read(filepath.Join(dir, "plan.json"), p.PlanHash); err != nil {
		t.Fatal(err)
	}
	p.Objects[0].Mappings[1].Transform.Impact = "different"
	p.PlanHash, _ = p.Hash()
	if p.Publish(filepath.Join(t.TempDir(), "edited")) == nil {
		t.Fatal("self-hashed transform with a different impact was accepted")
	}
	o.Columns[1].Name = "renamed"
	if q := makePlan(nil); q.Executable || q.Objects[0].Mappings[1].Transform.Approved {
		t.Fatal("new source structure retained stale approval")
	}
}
