//go:build dm8

package main_test

import (
	"path/filepath"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/testkit/progbench"
)

// The SQL Server trigger and its DM8 counterpart are each one object.
// Reopen both trusted records after review, independently of the gate JSON.
func (c dmChallenge) sealFiring(trial string, member progbench.MemberProof, draft progbench.Files, g progbench.Gate, r *difftest.Report) (string, error) {
	root, err := workspace.Open(filepath.Dir(c.dir))
	if err != nil {
		return "", err
	}
	defer root.Close()
	p, err := root.Plan()
	if err != nil || !p.TriggerDeferred(c.StableID, c.TableID) || p.PlanHash != c.context.PlanHash {
		return "", artifact.ErrInvalid
	}
	inv := root.Inventory
	obj, ok := inv.Find(c.StableID)
	host, found := inv.TriggerParent(obj)
	e := r.Trigger
	if !ok || !found || obj.Trigger == nil || host.StableID != c.TableID || host.Schema+"."+host.Name != c.Table || len(inv.TriggerBlockers(obj)) != 0 ||
		!e.Valid() || !r.Verifiable() || e.FunctionID != "" || e.TableID != c.TableID || e.Level != obj.Trigger.Level || e.Timing != obj.Trigger.Timing ||
		!slices.Equal(e.Events, obj.Trigger.Events) || len(e.Tables) != len(c.context.Relations) {
		return "", artifact.ErrInvalid
	}
	settings, err := artifact.Hash(struct {
		Inventory   string
		Environment inventory.Environment
		Trigger     inventory.Object
	}{inv.InventoryHash, inv.Environment, obj})
	if err != nil || settings != e.SettingsHash {
		return "", artifact.ErrInvalid
	}
	reg, err := sandbox.Load(root)
	if err != nil || reg.Hash != r.Sandbox || reg.ProfileID != c.context.ProfileID ||
		reg.TestDependencies(obj, inv) != member.Dependencies {
		return "", artifact.ErrInvalid
	}
	for k, v := range reg.Inputs(c.context) {
		if v == "" || r.Inputs[k] != v {
			return "", artifact.ErrInvalid
		}
	}
	installed := reg.Objects[c.StableID]
	if installed.Kind != sandbox.Trigger || installed.Name != c.context.Target.Name || installed.PhysicalID <= 0 ||
		installed.SQLSHA256 != member.Translation || installed.Hash != member.TargetID {
		return "", artifact.ErrInvalid
	}
	for _, rel := range c.context.Relations {
		rec := reg.Objects[rel.StableID]
		if rec.Kind != sandbox.Table || rec.Name != rel.Name || rec.PhysicalID <= 0 || !slices.Contains(e.Tables, rel.StableID) {
			return "", artifact.ErrInvalid
		}
	}
	target := progbench.Binding{StableID: installed.Hash, TableID: reg.Objects[c.TableID].Hash}
	member.Trial = trial
	proof := progbench.Firing{Trial: trial, Source: c.Binding, Target: target, Trigger: member, Settings: settings, Suite: r.SuiteHash, Result: r.ResultHash}
	for _, k := range r.Cases {
		for _, statement := range k.Executed {
			proof.MaxAffected = max(proof.MaxAffected, statement.Affected)
		}
	}
	return proof.Seal(c.manifest, c.Task, trial, c.Binding, target, c.public, draft, g)
}
