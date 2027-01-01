//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

func OpenCleaner(ctx context.Context, c config.Target, report profile.Report) (load.Cleaner, error) {
	return openGuarded(ctx, c, report)
}

// ALL_DEPENDENCIES omits views in other schemas even when they reference
// this user's own tables. Require visibility of the database-wide catalog.
func unreferenced(ctx context.Context, q rowQuerier, name string) error {
	var refs int
	err := q.QueryRowContext(ctx, `SELECT
  (SELECT COUNT(*) FROM USER_TAB_PRIVS WHERE OWNER=USER AND TABLE_NAME=?)+
  (SELECT COUNT(*) FROM SYS.DBA_DEPENDENCIES WHERE REFERENCED_OWNER=USER AND REFERENCED_NAME=?)+
  (SELECT COUNT(*) FROM ALL_SYNONYMS WHERE TABLE_OWNER=USER AND TABLE_NAME=?)+
  (SELECT COUNT(*) FROM ALL_TRIGGERS WHERE TABLE_OWNER=USER AND TABLE_NAME=?)+
  (SELECT COUNT(*) FROM ALL_CONSTRAINTS C JOIN USER_CONSTRAINTS P
     ON C.R_OWNER=USER AND C.R_CONSTRAINT_NAME=P.CONSTRAINT_NAME WHERE P.TABLE_NAME=?)
  FROM DUAL`, name, name, name, name, name).Scan(&refs)
	if code(err) == -5504 {
		return load.ErrDependencyPrivilege
	}
	if err != nil {
		return err
	}
	if refs != 0 {
		return artifact.ErrInvalid
	}
	return nil
}

func (m *migration) InspectCleanup(ctx context.Context, in load.Cleanup) ([]load.RetiredData, error) {
	if err := m.Quiescent(ctx); err != nil {
		return nil, err
	}
	return m.inspectCleanup(ctx, in)
}

func (m *migration) inspectCleanup(ctx context.Context, in load.Cleanup) ([]load.RetiredData, error) {
	b := in.Binding
	// Reopen the immutable binding, including the complete rotation journal.
	live, err := load.ReadBinding(in.Dir)
	if err != nil || live.Hash != b.Hash {
		return nil, artifact.ErrInvalid
	}
	status, err := load.Observe(ctx, in.Dir, live, m)
	if err != nil {
		return nil, err
	}
	if len(status.Differences) != 0 || status.Status != in.Status {
		return nil, artifact.ErrInvalid
	}
	switch status.Status {
	case "DATA_LOADED", "SAMPLED", "READY_FOR_CUTOVER":
	default:
		return nil, artifact.ErrInvalid
	}
	m.owner = live.Identity
	// All three accepted states require the final, exact ledger, including
	// EXPECTED on every deferred step, the generator positions and all EOFs.
	if _, err := m.inspectLedger(ctx, "DATA_LOADED", live, in.Plan, in.Manifest); err != nil {
		return nil, err
	}
	if err := m.checkWriters(ctx, m.control, in.Plan, live.Tables); err != nil {
		return nil, err
	}
	entries := in.Plan.Tables()
	byID := map[string]int{}
	for i, o := range entries {
		byID[o.StableID] = i
	}
	actions := []load.RetiredData{}
	for _, g := range live.Retired {
		i, ok := byID[g.TableID]
		if !ok || entries[i].Direct == nil || live.Tables[i].Number <= g.Number {
			return nil, artifact.ErrInvalid
		}
		r, err := m.wholeState(ctx, in.Plan, in.Manifest, entries[i], g, in.Manifest.Tables[i], true)
		if err != nil {
			return nil, err
		}
		if r.state == "CLEARED" {
			n, err := m.Count(ctx, r.entry)
			if err != nil || n != 0 {
				return nil, errors.Join(artifact.ErrInvalid, err)
			}
			continue
		}
		if r.state != "RETIRED" {
			return nil, artifact.ErrInvalid
		}
		if err := unreferenced(ctx, m.control, r.entry.PhysicalName()); err != nil {
			return nil, err
		}
		if err := m.ownedRows(ctx, m.control, r.entry, g); err != nil {
			return nil, err
		}
		if r.proof.Rows > 0 {
			actions = append(actions, load.RetiredData{Generation: g, Rows: r.proof.Rows})
		}
	}
	return actions, m.Check(ctx)
}

// Pin a second session for transactional locks. The controller performs
// independent committed reads while no new DML or DDL may change the
// decision. No DELETE is sent until every candidate has been rechecked.
func (m *migration) ClearRetired(ctx context.Context, in load.Cleanup, approved []load.RetiredData, files func() error) error {
	if m.owner != in.Binding.Identity {
		return artifact.ErrInvalid
	}
	generationCheckpoint("before_cleanup_locks")
	if err := m.Quiescent(ctx); err != nil {
		return err
	}
	c, _, err := m.pin(ctx, m.db)
	if err != nil {
		return err
	}
	defer c.Close()
	// As with a chunk writer, join the session barrier before beginning
	// the transaction. The pool discards this session on close, including
	// when the outcome of a commit or rollback is unknown.
	if requestLock(ctx, c, 2*m.base.schema+1, 4, 0) != nil {
		return load.ErrGuard
	}
	if err := m.Check(ctx); err != nil {
		return err
	}
	tx, err := c.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lockTable := func(name, mode string) error {
		_, err := tx.ExecContext(ctx, "LOCK TABLE "+name+" IN "+mode+" MODE NOWAIT")
		return err
	}
	// SHARE excludes writers but lets the controller read the ledger.
	// EXCLUSIVE would also block that independent committed snapshot.
	for _, ddl := range controls {
		if err := lockTable(controlName(ddl), "SHARE"); err != nil {
			return err
		}
	}
	entries := map[string]plan.Entry{}
	for _, o := range in.Plan.Tables() {
		entries[o.StableID] = o
		if err := lockTable(o.TargetName, "SHARE"); err != nil {
			return err
		}
	}
	for _, g := range in.Binding.Retired {
		o, ok := entries[g.TableID]
		if !ok || o.Direct == nil {
			return artifact.ErrInvalid
		}
		if err := lockTable(m.stage(o, g.Number).TargetName, "SHARE"); err != nil {
			return err
		}
	}
	// The cleanup writer now holds the shared barrier. Check ownership
	// throughout this second inventory without trying to drain ourselves.
	current, err := m.inspectCleanup(ctx, in)
	if err != nil {
		return err
	}
	if !slices.Equal(current, approved) {
		return artifact.ErrInvalid
	}
	for _, g := range current {
		stage := m.stage(entries[g.TableID], g.Number)
		if err := lockTable(stage.TargetName, "EXCLUSIVE"); err != nil {
			return err
		}
		if err := unreferenced(ctx, tx, stage.PhysicalName()); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM "+stage.TargetName)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n != g.Rows {
			return errors.Join(artifact.ErrInvalid, err)
		}
		// Keep both the empty physical shell and every historical receipt.
		// The one-way transition and the deletion commit or roll back together.
		err = exactlyOne(tx.ExecContext(ctx, `UPDATE TABLE_GENERATIONS SET LOAD_STATE='CLEARED'
   WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND PHYSICAL_ID=? AND LOAD_STATE='RETIRED'
   AND EXISTS (SELECT 1 FROM USER_OBJECTS WHERE OBJECT_TYPE='TABLE' AND OBJECT_NAME=? AND OBJECT_ID=? AND STATUS='VALID')
   AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE JOB_STATE=? AND `+ownerWhere+")",
			append([]any{m.owner.RunID, g.TableID, g.Number, g.PhysicalID, stage.PhysicalName(), g.PhysicalID, in.Status}, ownerArgs(m.owner)...)...))
		if err != nil {
			return err
		}
	}
	generationCheckpoint("after_cleanup_delete")
	if err := m.Check(ctx); err != nil {
		return err
	}
	if err := privateAccess(ctx, tx); err != nil {
		return err
	}
	if err := files(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}
