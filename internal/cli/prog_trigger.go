package cli

import (
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/twin"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// Bind to the exact source snapshot as well as the session and activation
// flags. This includes every implicit firing edge, not just the root body.
func (s *subject) triggerSettings() (string, error) {
	i := s.root.Inventory
	return artifact.Hash(struct {
		Inventory   string
		Environment inventory.Environment
		Trigger     inventory.Object
	}{i.InventoryHash, i.Environment, s.space.Object})
}

func (s *subject) triggerContract(k *difftest.Contract) error {
	o := s.space.Object
	if o.Trigger == nil || s.context.Target.Kind != inventory.Trigger || s.context.Target.Returns != nil || len(s.context.Target.Parameters) != 0 ||
		s.root.Inventory.Source.Kind != "sqlserver" || s.builder.plan.Target.Kind != "dm8" {
		return artifact.ErrInvalid
	}
	hash, err := s.triggerSettings()
	if err != nil {
		return err
	}
	k.Trigger = &difftest.Trigger{QualifiedName: o.QualifiedName, Timing: o.Trigger.Timing, Level: o.Trigger.Level, Events: slices.Clone(o.Trigger.Events), SettingsHash: hash}
	if s.registry != nil {
		k.Trigger.Marker = s.registry.TransactionTable().Name
	}
	return nil
}

// Always check the exact source text of each member, including a trigger
// reached without a named CALL. The nested target binds to its own host.
func (s *subject) triggerMember(k *difftest.Contract) error {
	o := s.space.Object
	if k.Trigger == nil || o.Kind != inventory.Trigger || o.Trigger == nil {
		return twin.ErrTrigger
	}
	src, err := s.space.Read(workspace.SourceFile)
	if err != nil {
		return err
	}
	q, err := s.outline()
	if err != nil {
		return err
	}
	if err := twin.CheckTrigger(s.root.Inventory, o, q, src); err != nil {
		return err
	}
	for _, rel := range s.context.Relations {
		if rel.StableID != o.Trigger.TableID {
			continue
		}
		var id int64
		if s.registry != nil {
			id = s.registry.Objects[o.StableID].PhysicalID
		}
		k.Trigger.Chain = append(k.Trigger.Chain, difftest.TriggerBinding{PhysicalID: id, StableID: o.StableID, TableID: rel.StableID, Table: rel.Name, Target: s.context.Target.Name, Timing: o.Trigger.Timing, Events: slices.Clone(o.Trigger.Events)})
		return nil
	}
	return twin.ErrTrigger
}

// The DML proof belongs to this particular object and its host. Do not
// infer an association from a name or accept a function's scalar test.
func (s *subject) matchesTrigger(e *difftest.TriggerEvidence) bool {
	o := s.space.Object
	if o.Kind != inventory.Trigger {
		return e == nil
	}
	t := o.Trigger
	if t == nil || !e.Valid() || e.FunctionID != "" || t.TableID != e.TableID || t.Timing != e.Timing ||
		t.Level != e.Level || !slices.Equal(t.Events, e.Events) {
		return false
	}
	sum, err := s.triggerSettings()
	return err == nil && sum == e.SettingsHash
}
