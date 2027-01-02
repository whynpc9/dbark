package plan_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

// No source DML. Both inspected modules are exclusions from the #1 data
// phase. The host table and view must still be delivered and verified.
func TestTriggerDataPhaseSQLServer(t *testing.T) {
	server := testkit.StartDatabase(t, "sqlserver")
	server.SQL(t, `CREATE DATABASE plan39
GO
USE plan39
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
GO
CREATE TABLE dbo.Lines(id int PRIMARY KEY, qty int NULL)
CREATE TABLE dbo.Audit(id int PRIMARY KEY, before_qty int NULL, after_qty int NULL)
GO
CREATE VIEW dbo.LineView AS SELECT id,qty FROM dbo.Lines
GO
CREATE TRIGGER dbo.tr_lines ON dbo.Lines AFTER UPDATE AS
 INSERT dbo.Audit(id,before_qty,after_qty) SELECT i.id,d.qty,i.qty FROM inserted i JOIN deleted d ON d.id=i.id
GO
CREATE TRIGGER dbo.tr_view ON dbo.LineView INSTEAD OF INSERT AS
 INSERT dbo.Lines(id,qty) SELECT id,qty FROM inserted
GO`)
	db, err := source.Open(source.SQLServer, strings.Replace(server.DSN("sa", server.Password), "database=master", "database=plan39", 1), server.CAFile)
	if err != nil {
		t.Fatal("disposable connection")
	}
	defer db.Close()
	cfg, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Source.Schemas = []string{"dbo"}
	inspect := func() catalog.Inventory {
		inv, err := catalog.InspectSQLServer(t.Context(), db, cfg.Source.Schemas, nil)
		if err != nil || !inv.Complete {
			t.Fatal("catalog incomplete", inv.Gaps)
		}
		return inv
	}
	inv := inspect()
	for _, o := range inv.Objects {
		if o.Kind == "sql_trigger" {
			cfg.Policy.Exclusions = append(cfg.Policy.Exclusions, config.Exclusion{ObjectID: o.StableID, Reason: "defer to program review", Approval: config.Approval{Ref: "DB-39"}})
		}
	}
	if len(cfg.Policy.Exclusions) != 2 {
		t.Fatal("not both source triggers")
	}
	r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	measuredViews(&cfg, &r)
	makePlan := func() plan.Plan {
		p, err := plan.Build(inv, cfg, r)
		if err != nil {
			t.Fatal("planning", err)
		}
		return p
	}
	draft := makePlan()
	for i, e := range cfg.Policy.Exclusions {
		idx := slices.IndexFunc(draft.Objects, func(o plan.Entry) bool { return o.StableID == e.ObjectID })
		if idx < 0 || draft.Objects[idx].Exclusion == nil {
			t.Fatal("unreviewable trigger")
		}
		cfg.Policy.Exclusions[i].Hash = draft.Objects[idx].Exclusion.Hash
	}
	p := makePlan()
	if !p.Executable || len(p.Views()) != 1 || len(p.Tables()) != 2 || p.DeferredTriggers == nil || len(p.DeferredTriggers.Items) != 2 {
		for _, o := range p.Objects {
			t.Log(o.Kind, o.Name, o.Features, o.Reasons, o.Dependencies)
		}
		t.Fatal("valid hosts blocked", p.Blockers, p.Target.Missing)
	}
	if _, err := p.Embedded(p.PlanHash); err != nil {
		t.Fatal("embedded plan", err)
	}
	if next, err := p.Rebuild(inspect(), cfg, r); err != nil || next.PlanHash != p.PlanHash {
		t.Fatal("live deferral changed")
	}
	server.SQL(t, "USE plan39\nGO\nALTER TRIGGER dbo.tr_view ON dbo.LineView INSTEAD OF INSERT AS BEGIN RETURN END\nGO")
	if next, err := p.Rebuild(inspect(), cfg, r); err == nil && next.Executable {
		t.Fatal("accepted changed live definition")
	}
}
