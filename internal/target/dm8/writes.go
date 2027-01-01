//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
)

// The operator closes the migration window in MIGRATION_JOBS before
// cutover. Also reject object grants that expose this dedicated schema
// to writers, even if the first application transaction has not run yet.
func privateAccess(ctx context.Context, q rowQuerier) error {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM USER_TAB_PRIVS P WHERE P.OWNER=USER AND
  (P.PRIVILEGE IN ('INSERT','UPDATE','DELETE','ALTER','ALL') OR
   EXISTS (SELECT 1 FROM USER_SEQUENCES S WHERE S.SEQUENCE_NAME=P.TABLE_NAME))`).Scan(&n)
	if err != nil {
		return err
	}
	if n != 0 {
		return artifact.ErrInvalid
	}
	return nil
}

// DM8 exposes the transaction that last wrote each row as TRXID. Compare
// both directions in a single statement snapshot so a late worker COMMIT
// makes its rows and its receipt visible together. This includes holes,
// empty tables, updates with unchanged counts and duplicate heap rows.
// Neither business values nor transaction identifiers leave the database.
func (m *migration) ownedRows(ctx context.Context, q rowQuerier, o plan.Entry, g load.Generation) error {
	// A secondary index carries the TRXID of its own entry. DM8 may
	// otherwise read only the primary-key index and miss a non-key UPDATE.
	// Derive the base index hint solely from its numeric catalog identity.
	var indexID int64
	var name string
	err := q.QueryRowContext(ctx, `SELECT I.INDEX_NAME,K.OBJECT_ID FROM USER_INDEXES I
		JOIN USER_OBJECTS K ON K.OBJECT_NAME=I.INDEX_NAME AND K.OBJECT_TYPE='INDEX'
		JOIN USER_OBJECTS T ON T.OBJECT_NAME=I.TABLE_NAME AND T.OBJECT_TYPE='TABLE'
		WHERE T.OBJECT_ID=? AND T.OBJECT_NAME=? AND T.STATUS='VALID' AND K.STATUS='VALID'
		AND I.INDEX_TYPE='CLUSTER' AND I.GENERATED='Y' AND I.STATUS='VALID'`,
		g.PhysicalID, o.PhysicalName()).Scan(&name, &indexID)
	cluster := "INDEX" + strconv.FormatInt(indexID, 10)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if indexID <= 0 || name != cluster {
		return artifact.ErrInvalid
	}
	var changed int64
	err = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM
  (SELECT /*+ INDEX(D,`+cluster+`) */ D.TRXID AS WRITER,COUNT(*) AS QTY FROM `+o.TargetName+` D GROUP BY D.TRXID) X
  FULL OUTER JOIN (SELECT FINAL_XID,ROW_QTY FROM CHUNK_RECEIPTS
   WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND PHYSICAL_ID=? AND PLAN_HASH=? AND CAPTURE_HASH=?
     AND COMPLETED=1 AND CLAIM_XID=FINAL_XID AND CLAIM_SID=FINAL_SID AND ROW_QTY>0) R
  ON X.WRITER=R.FINAL_XID
  WHERE X.WRITER IS NULL OR R.FINAL_XID IS NULL OR X.QTY<>R.ROW_QTY`,
		m.owner.RunID, g.TableID, g.Number, g.PhysicalID, m.owner.PlanHash, m.owner.CaptureHash).Scan(&changed)
	if err != nil {
		return err
	}
	if changed != 0 {
		return artifact.ErrInvalid
	}
	return nil
}

// Unpublished direct stages are never used as a public table or resumed
// by position. They must pass an independent full comparison at publication.
// Retired stages get their own ownership check immediately before cleanup.
func (m *migration) checkWriters(ctx context.Context, q rowQuerier, p plan.Plan, tables []load.Generation) error {
	if err := privateAccess(ctx, q); err != nil {
		return err
	}
	entries := p.Tables()
	if len(entries) != len(tables) {
		return artifact.ErrInvalid
	}
	for i, o := range entries {
		g := tables[i]
		if g.TableID != o.StableID {
			return artifact.ErrInvalid
		}
		if o.Direct != nil {
			var published int
			err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM TABLE_GENERATIONS
     WHERE RUN_ID=? AND TABLE_ID=? AND GENERATION_NO=? AND PHYSICAL_ID=? AND LOAD_STATE='DATA_LOADED'`,
				m.owner.RunID, g.TableID, g.Number, g.PhysicalID).Scan(&published)
			if err != nil {
				return err
			}
			if published == 0 {
				continue
			}
		}
		if err := m.ownedRows(ctx, q, o, g); err != nil {
			return err
		}
	}
	return nil
}
