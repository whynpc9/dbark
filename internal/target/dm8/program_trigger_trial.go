//go:build dm8

package dm8

import (
	"context"
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
)

// The sandbox may hold many independently compiled objects. Nothing
// outside this trial's checked closure may fire on the fixture rows, even
// when the trial is for a function or procedure.
func (t *programTrial) checkTriggers(ctx context.Context, paused []difftest.TriggerBinding) error {
	k := t.contract
	tables := make(map[string]string)
	for _, o := range k.Tables {
		tables[o.Target] = o.StableID
	}
	expected := make(map[string]difftest.TriggerBinding)
	if tr := k.Trigger; tr != nil {
		if k.Procedure != nil || len(tr.Chain) == 0 || len(k.Tables) == 0 || tr.Chain[0].StableID != k.StableID || tr.Chain[0].Target != k.Target ||
			tr.Chain[0].TableID != tr.Parent.StableID || tr.Chain[0].Table != tr.Parent.Target ||
			!slices.Equal(tr.Chain[0].Events, tr.Events) || tr.Chain[0].Timing != tr.Timing {
			return difftest.ErrDML
		}
		for _, b := range tr.Chain {
			if b.Timing == "instead_of" && b.StableID == k.StableID && tables[b.Table] == "" {
				tables[b.Table] = b.TableID
			}
			if b.PhysicalID <= 0 || b.TableID == "" || tables[b.Table] != b.TableID || b.Target == "" || expected[b.Target].StableID != "" {
				return difftest.ErrDML
			}
			expected[b.Target] = b
		}
	}
	if k.HasEffects() {
		tables[t.markerName()] = "marker"
	}
	if len(tables) == 0 {
		return nil
	}
	rows, err := t.box.conn.QueryContext(ctx, "SELECT OWNER,TRIGGER_NAME,TABLE_NAME FROM ALL_TRIGGERS WHERE TABLE_OWNER=USER")
	if err != nil {
		return err
	}
	defer rows.Close()
	var found []difftest.TriggerBinding
	for rows.Next() {
		var owner, name, table string
		if err := rows.Scan(&owner, &name, &table); err != nil {
			return err
		}
		if _, ok := tables[table]; !ok {
			continue
		}
		b, ok := expected[name]
		if !ok || owner != t.box.user || b.Table != table {
			return sandbox.ErrNotCompiled
		}
		delete(expected, name)
		found = append(found, b)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if len(expected) > 0 {
		return sandbox.ErrNotCompiled
	}
	for _, b := range found {
		enabled, err := t.binding(ctx, b)
		if err != nil {
			return err
		}
		if enabled == slices.ContainsFunc(paused, func(p difftest.TriggerBinding) bool { return p.PhysicalID == b.PhysicalID }) {
			return sandbox.ErrNotCompiled
		}
	}
	return nil
}

func (t *programTrial) binding(ctx context.Context, b difftest.TriggerBinding) (bool, error) {
	var n int
	if err := t.box.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM USER_OBJECTS
 WHERE OBJECT_NAME=? AND OBJECT_ID=? AND OBJECT_TYPE='TRIGGER' AND STATUS='VALID'`, b.Target, b.PhysicalID).Scan(&n); err != nil {
		return false, err
	}
	if n != 1 {
		return false, sandbox.ErrNotCompiled
	}
	d, err := triggerDetails(ctx, t.box.conn, b.Target)
	if err != nil {
		return false, err
	}
	if d.Table != b.Table || d.Timing != b.Timing || !slices.Equal(d.Events, b.Events) ||
		d.Timing == "after" && d.Kind != sandbox.Table || d.Timing == "instead_of" && d.Kind != sandbox.View {
		return false, sandbox.ErrNotCompiled
	}
	return d.Enabled, nil
}

// DDL commits on DM8. Suspend only the registered INSERT triggers on
// nonempty physical seeds, before opening the setup transaction. Restore
// after committing or rolling back those rows. No DDL in the measured call.
func (t *programTrial) seedTriggers(c difftest.Call) []difftest.TriggerBinding {
	var result []difftest.TriggerBinding
	if tr := t.contract.Trigger; tr != nil {
		for i, o := range t.contract.Tables {
			if len(c.Rows[i]) == 0 {
				continue
			}
			for _, b := range tr.Chain {
				if b.TableID == o.StableID && slices.Contains(b.Events, "insert") {
					result = append(result, b)
				}
			}
		}
	}
	return result
}

func (t *programTrial) activation(ctx context.Context, bindings []difftest.TriggerBinding, enable bool) error {
	var result error
	for _, b := range bindings {
		enabled, err := t.binding(ctx, b)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if enabled == enable {
			continue
		}
		action := " DISABLE"
		if enable {
			action = " ENABLE"
		}
		warned, err := t.box.exec(ctx, "ALTER TRIGGER "+ident(t.box.user)+"."+ident(b.Target)+action)
		if warned {
			err = errors.Join(err, sandbox.ErrNotCompiled)
		}
		result = errors.Join(result, err)
	}
	if enable {
		bindings = nil
	}
	return errors.Join(result, t.checkTriggers(ctx, bindings))
}
