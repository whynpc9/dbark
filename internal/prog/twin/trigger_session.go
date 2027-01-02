package twin

import (
	"context"
	"errors"
	"slices"
	"strings"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/sqlcall"
	"github.com/whynpc9/dbark/internal/source"
)

// Require the same set of active triggers on every participating object,
// including tables reached indirectly and the view that receives the DML.
// An extra trigger in the twin must never get to run, even during seeding.
func (s *Session) triggerBindings(ctx context.Context) error {
	t := s.contract.Trigger
	want := s.expected
	if t == nil || s.contract.Procedure != nil || len(want.Routines) == 0 || len(t.Chain) != len(want.Routines) || len(s.tables) == 0 ||
		want.Routines[0].StableID != s.contract.StableID || t.Chain[0].StableID != s.contract.StableID ||
		t.Chain[0].TableID != t.Parent.StableID || !slices.Equal(t.Chain[0].Events, t.Events) || t.Chain[0].Timing != t.Timing {
		return ErrTrigger
	}
	hosts := make(map[string]inventory.Object)
	for _, o := range want.Routines {
		if o.Kind != inventory.Trigger || o.Trigger == nil || len(want.Inventory.TriggerBlockers(o)) != 0 ||
			!slices.ContainsFunc(t.Chain, func(b difftest.TriggerBinding) bool {
				return b.StableID == o.StableID && b.TableID == o.Trigger.TableID && b.Timing == o.Trigger.Timing && slices.Equal(b.Events, o.Trigger.Events)
			}) {
			return ErrTrigger
		}
		if _, dup := hosts[o.Trigger.TableID]; dup {
			return ErrTrigger
		}
		hosts[o.Trigger.TableID] = o
	}
	for _, rel := range slices.Concat(want.Tables, want.Views) {
		o, active := hosts[rel.StableID]
		if rel.StableID != rel.Key().ID(want.Inventory.Source) || (rel.Kind != "table" && rel.Kind != "view") ||
			(rel.StableID == t.Parent.StableID && (rel.Schema != t.Parent.Schema || rel.Name != t.Parent.Name)) {
			return ErrFixtures
		}
		if err := s.checkHost(ctx, rel, o, active); err != nil {
			return err
		}
		delete(hosts, rel.StableID)
	}
	if len(hosts) != 0 {
		return ErrTrigger
	}
	return nil
}

func (s *Session) checkHost(ctx context.Context, rel catalog.Object, o inventory.Object, active bool) error {
	q := catalog.QuoteSQLServer
	rows, err := s.conn.QueryContext(ctx, `SELECT OBJECT_SCHEMA_NAME(t.object_id),t.name,t.type,t.is_instead_of_trigger,t.is_not_for_replication,e.type_desc
FROM sys.triggers t LEFT JOIN sys.trigger_events e ON e.object_id=t.object_id
WHERE t.parent_class=1 AND t.parent_id=OBJECT_ID(@p1) AND t.is_disabled=0`, q(rel.Schema)+"."+q(rel.Name))
	if err != nil {
		return err
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var schema, name, kind, event string
		var instead, replication bool
		if err := rows.Scan(&schema, &name, &kind, &instead, &replication, &event); err != nil {
			return err
		}
		if !active || schema != o.Schema || name != o.Name || strings.TrimSpace(kind) != "TR" ||
			instead != (o.Trigger.Timing == "instead_of") || replication {
			return ErrTrigger
		}
		events = append(events, strings.ToLower(event))
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	slices.Sort(events)
	if active && !slices.Equal(o.Trigger.Events, events) {
		return ErrTrigger
	}
	return nil
}

func (s *Session) seedWithoutTriggers(tableID string) bool {
	return s.contract.Trigger != nil && slices.ContainsFunc(s.contract.Trigger.Chain, func(t difftest.TriggerBinding) bool {
		return t.TableID == tableID && slices.Contains(t.Events, "insert")
	})
}

// INSERT BULK with FIRE_TRIGGERS omitted seeds the checked, empty table
// inside the current transaction. It never disables a database object. Use
// the usual INSERT path for hosts without INSERT triggers. The exact typed
// snapshot must match the fixture before the measured statements start.
func (s *Session) bulkSeed(ctx context.Context, t table, rows [][]any) (err error) {
	if !s.seedWithoutTriggers(t.StableID) || t.prepare != "" || t.seed != nil || len(rows) == 0 {
		return ErrFixtures
	}
	var cols []string
	for _, f := range t.Columns {
		cols = append(cols, f.Source)
	}
	ctx, check := source.CheckMessages(ctx)
	stmt, err := s.conn.PrepareContext(ctx, mssql.CopyIn(t.name, mssql.BulkOptions{CheckConstraints: true, KeepNulls: true, FireTriggers: false}, cols...))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stmt.Close(), check()) }()
	for _, r := range rows {
		if len(r) != len(cols) {
			return ErrFixtures
		}
		args := make([]any, len(r))
		for i, v := range r {
			args[i] = sqlcall.Bind(t.Columns[i].Column, v)
		}
		if _, err = stmt.ExecContext(ctx, args...); err != nil {
			return err
		}
	}
	_, err = stmt.ExecContext(ctx)
	if err != nil {
		return err
	}
	// NOCOUNT is deliberately on. Read the actual table, never the
	// driver's optional bulk result count.
	if n, err := s.count(ctx, t.name); err != nil || n != int64(len(rows)) {
		return errors.Join(ErrFixtures, err)
	}
	return nil
}
