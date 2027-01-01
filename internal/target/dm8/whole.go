//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

// Names are derived from approved identities, never read from an editable
// cache or accepted as SQL from the ledger. Historical stages stay private.
func (m *migration) stage(o plan.Entry, number int) plan.Entry {
	sum, _ := artifact.Hash([]string{"stage", m.owner.RunID, o.StableID, fmt.Sprint(number)})
	name := "DBK_G_" + strings.ToUpper(sum[:32])
	if o.Names != nil {
		names := *o.Names
		names.Name = name
		o.Names = &names
	} else {
		o.Name = name
	}
	o.TargetName = quoteColumn(m.id.Namespace) + "." + quoteColumn(name)
	return o
}

func (m *migration) stageCreation(p plan.Plan, sealed capture.Manifest, o plan.Entry, number int) (creation, error) {
	stage := m.stage(o, number)
	ddl, err := sealed.CreateTable(p, stage)
	if err != nil {
		return creation{}, err
	}
	id := o.StableID
	if number != 1 {
		id, _ = artifact.Hash([]string{"replace", o.StableID, fmt.Sprint(number)})
	}
	return m.creation("TABLE", stage.PhysicalName(), id, ddl)
}

func (m *migration) publication(o plan.Entry, g load.Generation) creation {
	stage := m.stage(o, g.Number)
	id, _ := artifact.Hash([]string{"publish", o.StableID})
	rename := "ALTER TABLE " + stage.TargetName + " RENAME TO " + quoteColumn(o.PhysicalName())
	return creation{kind: "TABLE", name: o.PhysicalName(), private: stage.PhysicalName(), id: id,
		hash: artifact.SHA256([]byte(rename)), rename: rename}
}

type wholeRecord struct {
	state, publication string
	entry              plan.Entry
	proof              load.Batches
}

// Validate each committed batch and its place in this physical generation.
// A prefix is useful for diagnostics only. It never drives a source read.
func (m *migration) readBatches(ctx context.Context, g load.Generation, t capture.Table) (load.Batches, error) {
	var proof load.Batches
	rows, err := m.control.QueryContext(ctx, `SELECT RUN_ID,TABLE_ID,PHYSICAL_ID,PLAN_HASH,CAPTURE_HASH,CHUNK_ID,DESCRIPTOR_HASH,
		COALESCE(ROW_QTY,-1),COALESCE(DATA_DIGEST,'-'),
		CASE WHEN COMPLETED=1 AND CLAIM_SID=FINAL_SID AND CLAIM_XID=FINAL_XID THEN 1 ELSE 0 END
		FROM CHUNK_RECEIPTS WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? ORDER BY CHUNK_ID`, m.owner.RunID, g.TableID, g.Number)
	if err != nil {
		return proof, err
	}
	defer rows.Close()
	for rows.Next() {
		var run, table, approval, sealed, descriptor string
		var physical int64
		var valid int
		var c capture.Chunk
		if err := rows.Scan(&run, &table, &physical, &approval, &sealed, &c.ID, &descriptor, &c.Rows, &c.Digest, &valid); err != nil {
			return proof, err
		}
		w, err := m.owner.Work(plan.Entry{}, g, c)
		if err != nil || valid != 1 || run != m.owner.RunID || table != g.TableID || physical != g.PhysicalID ||
			approval != m.owner.PlanHash || sealed != m.owner.CaptureHash || descriptor != w.Key.Descriptor ||
			proof.Add(w) != nil || proof.Rows > t.Rows || c.Rows == 0 && t.Rows != 0 {
			return proof, target.ErrReceipt
		}
	}
	return proof, rows.Err()
}

func (m *migration) wholeState(ctx context.Context, p plan.Plan, sealed capture.Manifest, o plan.Entry, g load.Generation, t capture.Table, retired bool) (wholeRecord, error) {
	var r wholeRecord
	d, err := m.stageCreation(p, sealed, o, g.Number)
	if err != nil {
		return r, err
	}
	var chunks, rows sql.NullInt64
	var manifest sql.NullString
	var valid int
	err = m.control.QueryRowContext(ctx, `SELECT G.LOAD_STATE,R.CHUNK_QTY,R.ROW_QTY,R.MANIFEST_HASH,
		CASE WHEN R.RUN_ID IS NULL OR R.PHYSICAL_ID=G.PHYSICAL_ID THEN 1 ELSE 0 END
		FROM TABLE_GENERATIONS G JOIN DDL_STEPS D ON D.RUN_ID=G.RUN_ID AND D.PHYSICAL_ID=G.PHYSICAL_ID
		LEFT JOIN TABLE_RECEIPTS R ON R.RUN_ID=G.RUN_ID AND R.TABLE_ID=G.TABLE_ID AND R.GENERATION_NO=G.GENERATION_NO
		WHERE G.RUN_ID=? AND G.TABLE_ID=? AND G.GENERATION_NO=? AND G.PHYSICAL_ID=? AND G.SHAPE_HASH=?
		AND D.STEP_ID=? AND D.STEP_STATE='EXPECTED' AND D.EXPECTED_HASH=?`, m.owner.RunID, g.TableID, g.Number,
		g.PhysicalID, o.Fingerprint, d.id, d.hash).Scan(&r.state, &chunks, &rows, &manifest, &valid)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (valid != 1 || retired != (r.state == "RETIRED" || r.state == "CLEARED")) {
		return r, artifact.ErrInvalid
	}
	if err != nil {
		return r, err
	}
	r.proof, err = m.readBatches(ctx, g, t)
	if err != nil {
		return r, err
	}
	switch r.state {
	case "READY", "LOADING", "RETIRING", "RETIRED", "CLEARED":
		if manifest.Valid || r.state == "READY" && r.proof.Count != 0 {
			return r, target.ErrReceipt
		}
	case "SEALED", "DATA_LOADED":
		sum, err := r.proof.ManifestHash(t)
		if err != nil || !manifest.Valid || manifest.String != sum || !chunks.Valid || chunks.Int64 != int64(r.proof.Count) || !rows.Valid || rows.Int64 != t.Rows {
			return r, target.ErrReceipt
		}
	default:
		return r, artifact.ErrInvalid
	}
	r.entry = m.stage(o, g.Number)
	if retired {
		id, err := m.confirmTable(ctx, withoutPendingKeys(r.entry, nil))
		if err != nil || id != g.PhysicalID {
			return r, errors.Join(artifact.ErrInvalid, err)
		}
		return r, nil
	}
	pub := m.publication(o, g)
	err = m.control.QueryRowContext(ctx, `SELECT STEP_STATE FROM DDL_STEPS
		WHERE RUN_ID=? AND STEP_ID=? AND EXPECTED_HASH=? AND PHYSICAL_ID=?`,
		m.owner.RunID, pub.id, pub.hash, g.PhysicalID).Scan(&r.publication)
	if errors.Is(err, sql.ErrNoRows) {
		return r, artifact.ErrInvalid
	}
	if err != nil {
		return r, err
	}
	if r.publication != "PENDING" && r.publication != "INTENT" && r.publication != "EXPECTED" ||
		(r.state == "DATA_LOADED") != (r.publication == "EXPECTED") ||
		r.publication == "INTENT" && r.state != "SEALED" {
		return r, artifact.ErrInvalid
	}
	found, _, err := m.locate(ctx, pub, g.PhysicalID, r.publication == "EXPECTED", func(string, int64) error { return nil })
	if err != nil {
		return r, err
	}
	if found.name == pub.name {
		if r.publication == "PENDING" {
			return r, artifact.ErrInvalid
		}
		r.entry = o
	}
	return r, nil
}

func (m *migration) CompleteWhole(ctx context.Context, g load.Generation, t capture.Table, proof load.Batches) error {
	generationCheckpoint("after_direct_eof")
	if err := m.Quiescent(ctx); err != nil {
		return err
	}
	sum, err := proof.ManifestHash(t)
	if err != nil {
		return err
	}
	got, err := m.readBatches(ctx, g, t)
	if err != nil || got != proof {
		return errors.Join(target.ErrReceipt, err)
	}
	if err := m.sealTable(ctx, g, t, proof.Count, sum, "SEALED"); err != nil {
		return err
	}
	generationCheckpoint("after_direct_receipt")
	return nil
}

// PublishWhole has no CREATE path. A lost rename reply is admissible only
// for the independently anchored ID, with a matching INTENT and complete
// receipt. Repeat full validation even when the rename already happened.
func (m *migration) PublishWhole(ctx context.Context, o plan.Entry, g load.Generation, t capture.Table, proof load.Batches, freeze func() error, verify func(plan.Entry) error) error {
	if err := m.Quiescent(ctx); err != nil {
		return err
	}
	pub := m.publication(o, g)
	sum, err := proof.ManifestHash(t)
	if err != nil {
		return err
	}
	check := func(name string, id int64) error {
		entry := o
		if name == pub.private {
			entry = m.stage(o, g.Number)
		}
		live, err := m.confirmTable(ctx, withoutPendingKeys(entry, nil))
		if err != nil || live != id || id != g.PhysicalID {
			return errors.Join(artifact.ErrInvalid, err)
		}
		return nil
	}
	current, _, err := m.locate(ctx, pub, g.PhysicalID, false, check)
	if err != nil {
		return err
	}
	statement := `SELECT D.STEP_STATE FROM DDL_STEPS D
		JOIN TABLE_GENERATIONS G ON G.RUN_ID=D.RUN_ID AND G.PHYSICAL_ID=D.PHYSICAL_ID
		JOIN TABLE_RECEIPTS R ON R.RUN_ID=G.RUN_ID AND R.TABLE_ID=G.TABLE_ID AND R.GENERATION_NO=G.GENERATION_NO
		WHERE D.RUN_ID=? AND D.STEP_ID=? AND D.PHYSICAL_ID=? AND D.EXPECTED_HASH=?
		AND G.TABLE_ID=? AND G.GENERATION_NO=? AND G.LOAD_STATE='SEALED'
		AND R.PHYSICAL_ID=G.PHYSICAL_ID AND R.MANIFEST_HASH=? AND R.CHUNK_QTY=? AND R.ROW_QTY=?`
	args := []any{m.owner.RunID, pub.id, g.PhysicalID, pub.hash, g.TableID, g.Number, sum, proof.Count, t.Rows}
	var state string
	if err := m.control.QueryRowContext(ctx, statement, args...).Scan(&state); err != nil {
		return errors.Join(artifact.ErrInvalid, err)
	}
	if state != "INTENT" && (state != "PENDING" || current.name != pub.private) {
		return artifact.ErrInvalid
	}
	stage := o
	if current.name == pub.private {
		stage = m.stage(o, g.Number)
	}
	if err := verify(stage); err != nil {
		return err
	}
	if err := freeze(); err != nil {
		return err
	}
	if err := m.Check(ctx); err != nil {
		return err
	}
	if state == "PENDING" {
		if err := exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='INTENT'
			WHERE RUN_ID=? AND STEP_ID=? AND PHYSICAL_ID=? AND EXPECTED_HASH=? AND STEP_STATE='PENDING'
			AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE JOB_STATE='LOADING' AND `+ownerWhere+")", append(args[:4:4], ownerArgs(m.owner)...)...)); err != nil {
			return errors.Join(load.ErrUnknown, err)
		}
	}
	generationCheckpoint("before_publish")
	if _, err := m.publish(ctx, pub, g.PhysicalID, false, check, nil, freeze); err != nil {
		return err
	}
	if err := m.Check(ctx); err != nil {
		return err
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, statement, args...).Scan(&state); err != nil || state != "INTENT" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='EXPECTED'
		WHERE RUN_ID=? AND STEP_ID=? AND PHYSICAL_ID=? AND EXPECTED_HASH=? AND STEP_STATE='INTENT'`, args[:4]...)); err != nil {
		return err
	}
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE TABLE_GENERATIONS SET LOAD_STATE='DATA_LOADED'
		WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND PHYSICAL_ID=? AND LOAD_STATE='SEALED'
		AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE JOB_STATE='LOADING' AND `+ownerWhere+")",
		append([]any{m.owner.RunID, g.TableID, g.Number, g.PhysicalID}, ownerArgs(m.owner)...)...)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

type wholeInventory struct {
	current             map[string]wholeRecord
	staged              map[string]plan.Entry
	retained            []string
	oldBatches, batches int
}

// Only explicitly bound history can extend the approved namespace. Keep
// retired receipts in the accounting without crediting the current load.
func (m *migration) inspectWhole(ctx context.Context, p plan.Plan, sealed capture.Manifest) (wholeInventory, error) {
	w := wholeInventory{current: map[string]wholeRecord{}, staged: map[string]plan.Entry{}}
	entries := p.Tables()
	byID := make(map[string]int)
	for i, o := range entries {
		if o.Direct == nil {
			continue
		}
		if m.binding.FormatVersion < load.RecoveryVersion {
			return w, artifact.ErrInvalid
		}
		byID[o.StableID] = i
		r, err := m.wholeState(ctx, p, sealed, o, m.binding.Tables[i], sealed.Tables[i], false)
		if err != nil {
			return w, err
		}
		if r.state == "RETIRING" {
			return w, artifact.ErrInvalid
		}
		w.current[o.StableID] = r
		w.batches += r.proof.Count
		if r.state != "DATA_LOADED" {
			w.staged[o.StableID] = r.entry
		}
	}
	for _, g := range m.binding.Retired {
		i, ok := byID[g.TableID]
		if !ok {
			return w, artifact.ErrInvalid
		}
		r, err := m.wholeState(ctx, p, sealed, entries[i], g, sealed.Tables[i], true)
		if err != nil {
			return w, err
		}
		w.oldBatches += r.proof.Count
		w.retained = append(w.retained, r.entry.PhysicalName())
	}
	return w, nil
}
