//go:build dm8

package dm8

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"

	"github.com/whynpc9/dbark/internal/load"
)

var errGuard = load.ErrGuard

func lock(ctx context.Context, c *sql.Conn, id, expect int) error {
	return requestLock(ctx, c, id, 6, expect)
}

func requestLock(ctx context.Context, c *sql.Conn, id, mode, expect int) error {
	var result int
	if err := c.QueryRowContext(ctx, "SELECT DBMS_LOCK.REQUEST(?,?,0,FALSE) FROM DUAL", id, mode).Scan(&result); err != nil {
		return err
	}
	if result != expect {
		return errGuard
	}
	return nil
}

func convertLock(ctx context.Context, c *sql.Conn, id, mode, expect int) error {
	var rc int
	if err := c.QueryRowContext(ctx, "SELECT DBMS_LOCK.CONVERT2(?,?,0) FROM DUAL", id, mode).Scan(&rc); err != nil || rc != expect {
		return errGuard
	}
	return nil
}

func unlock(ctx context.Context, c *sql.Conn, id int) error {
	var result int
	if err := c.QueryRowContext(ctx, "SELECT DBMS_LOCK.RELEASE(?) FROM DUAL", id).Scan(&result); err != nil {
		return err
	}
	if result != 0 {
		return errGuard
	}
	return nil
}

// Both database-scoped lock numbers derive from the actual schema ID, never
// a client-supplied run ID. Keep the control session pinned through cleanup.
func (f *sessions) guard(ctx context.Context) error {
	peer, _, err := f.pin(ctx, f.db)
	if err != nil {
		return err
	}
	defer peer.Close()
	for _, id := range []int{2 * f.base.schema, 2*f.base.schema + 1} {
		if err = lock(ctx, f.control, id, 0); err != nil {
			return err
		}
		// A zero-timeout competing request must time out, including after
		// the acquiring statement's auto-commit.
		if err = lock(ctx, peer, id, 1); err != nil {
			return err
		}
		if err = unlock(ctx, f.control, id); err != nil {
			return err
		}
		if err = lock(ctx, peer, id, 0); err != nil {
			return err
		}
		if err = lock(ctx, f.control, id, 1); err != nil {
			return err
		}
		if err = unlock(ctx, peer, id); err != nil {
			return err
		}
		if err = lock(ctx, f.control, id, 0); err != nil {
			return err
		}
	}
	// A worker can survive the controller's disconnect. Prove that it
	// prevents an exclusive conversion until its session lock is released.
	barrier := 2*f.base.schema + 1
	if convertLock(ctx, f.control, barrier, 4, 0) != nil ||
		requestLock(ctx, peer, barrier, 4, 0) != nil ||
		convertLock(ctx, f.control, barrier, 6, 1) != nil ||
		unlock(ctx, peer, barrier) != nil {
		return errGuard
	}
	f.guarded = true
	return f.Quiescent(ctx)
}

func (f *sessions) checkGuard(ctx context.Context) error {
	return f.checkLocks(ctx, false)
}

// Quiescent is required before taking over scheduling or executing DDL.
// A new controller may reconcile claims under the shared lock, but must
// prove that no old writer remains before it can start any work.
func (f *sessions) Quiescent(ctx context.Context) error {
	return f.checkLocks(ctx, true)
}

func (f *sessions) checkLocks(ctx context.Context, drain bool) error {
	f.guardMu.Lock()
	defer f.guardMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !f.guarded || f.lostGuard.Load() {
		return errGuard
	}
	// Conversion requires ownership. REQUEST could reacquire a lost lock.
	id := 2 * f.base.schema
	if convertLock(ctx, f.control, id, 6, 0) != nil ||
		drain && convertLock(ctx, f.control, id+1, 6, 0) != nil ||
		convertLock(ctx, f.control, id+1, 4, 0) != nil {
		f.lostGuard.Store(true)
		return errGuard
	}
	return nil
}

func (f *sessions) empty(ctx context.Context) error {
	var count int
	err := f.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM USER_OBJECTS").Scan(&count)
	if err != nil {
		return err
	}
	if count != 0 {
		return errors.New("expected an empty probe schema")
	}
	return nil
}

// Only names created successfully during this invocation may be dropped.
func (f *fixture) setup(ctx context.Context) error {
	if err := f.empty(ctx); err != nil {
		return err
	}
	prefix := "DBK_" + strings.ToUpper(rand.Text()[:16])
	for _, table := range []struct {
		dest            *string
		suffix, columns string
	}{
		{&f.ledger, "_L", `CHUNK_KEY VARCHAR(48) PRIMARY KEY, SPEC VARCHAR(16) NOT NULL,
			CLAIM_SID BIGINT NOT NULL, CLAIM_XID BIGINT NOT NULL, FINISHED INT DEFAULT 0 NOT NULL,
			QTY BIGINT, CHECKSUM_HEX VARCHAR(64), FINAL_SID BIGINT, FINAL_XID BIGINT`},
		{&f.data, "_D", `CHUNK_KEY VARCHAR(48) NOT NULL, SEQ_NO INT NOT NULL, PAYLOAD VARCHAR(64) NOT NULL,
			W_SID BIGINT NOT NULL, W_XID BIGINT NOT NULL, PRIMARY KEY (CHUNK_KEY,SEQ_NO)`},
		{&f.locks, "_R", "ID INT PRIMARY KEY, MARKER INT NOT NULL"},
		{&f.fixed, "_F", "ID INT PRIMARY KEY, VAL BINARY(7900)"},
		{&f.variable, "_B", "ID INT PRIMARY KEY, VAL VARBINARY(8000)"},
		{&f.values, "_V", `ID INT PRIMARY KEY, AMOUNT DECIMAL(38,8), TXT VARCHAR(128), LOCAL_TS TIMESTAMP(6),
			ORIGINAL_TS TIMESTAMP(6) WITH TIME ZONE, BITS VARBINARY(64), GUID VARBINARY(16),
			LARGE_BIN BLOB, LARGE_TEXT CLOB, FLAG BIT, FP DOUBLE PRECISION, DAY_VAL DATE,
			CLOCK_VAL TIME(6), WALL_VAL TIMESTAMP(7), ZONE_VAL TIMESTAMP(7) WITH TIME ZONE,
			FIXED_BYTES BINARY(8), FRACTION_VAL DECIMAL(38,38), WHOLE_VAL DECIMAL(38,0)`},
	} {
		name := prefix + table.suffix
		if _, err := f.control.ExecContext(ctx, "CREATE TABLE "+name+" ("+table.columns+")"); err != nil {
			return err
		}
		*table.dest = name
	}
	for _, id := range []int{1, 2} {
		if err := exactlyOne(f.control.ExecContext(ctx, "INSERT INTO "+f.locks+" VALUES (?,0)", id)); err != nil {
			return err
		}
	}
	return nil
}

func (f *fixture) cleanup(ctx context.Context) error {
	if err := f.checkGuard(ctx); err != nil {
		return err
	}
	var failure error
	for _, name := range []string{f.fixed, f.variable, f.values, f.locks, f.data, f.ledger} {
		if name != "" {
			_, err := f.control.ExecContext(ctx, "DROP TABLE "+name)
			failure = errors.Join(failure, err)
		}
	}
	return failure
}

func (f *fixture) tableID(ctx context.Context, name string) (int64, error) {
	var id int64
	err := f.control.QueryRowContext(ctx, `SELECT O.OBJECT_ID FROM USER_OBJECTS O JOIN USER_TAB_COLUMNS C
		ON O.OBJECT_NAME=C.TABLE_NAME WHERE O.OBJECT_TYPE='TABLE' AND O.OBJECT_NAME=?
		AND C.COLUMN_ID=1 AND C.COLUMN_NAME='ID' AND C.DATA_TYPE='INT' AND C.NULLABLE='N'`, name).Scan(&id)
	return id, err
}

// Exercise the raw identifier budget, independently of escaping in the SQL.
// Register cleanup only after a successful CREATE, including unexpected ones.
func (f *fixture) identifiers(ctx context.Context) (err error) {
	prefix := f.locks + "_"
	name := prefix + strings.Repeat("表", (128-len(prefix))/3)
	name += strings.Repeat("x", 128-len(name))
	col := strings.Repeat("列", 42) + "ab"
	for _, tc := range []struct {
		name, col string
		want      int32
	}{
		{name, col, 0},
		{name + "X", "ID", -2051},
		{prefix + "wide", col + "X", -2051},
		{prefix + "reserved", "ROWID", -2111},
	} {
		if err := f.checkGuard(ctx); err != nil {
			return err
		}
		stmt := "CREATE TABLE " + quoteColumn(tc.name) + " (" + quoteColumn(tc.col) + ` INT PRIMARY KEY, "SELECT" INT, "a""b" INT)`
		_, createErr := f.control.ExecContext(ctx, stmt)
		if createErr == nil {
			defer func() {
				if guardErr := f.checkGuard(ctx); guardErr != nil {
					err = errors.Join(err, guardErr)
					return
				}
				_, dropErr := f.control.ExecContext(ctx, "DROP TABLE "+quoteColumn(tc.name))
				err = errors.Join(err, dropErr)
			}()
		}
		if tc.want == 0 && createErr != nil {
			return createErr
		}
		if tc.want != 0 && code(createErr) != tc.want {
			return errGolden
		}
	}
	var n int
	if err := f.control.QueryRowContext(ctx, `SELECT COUNT(*) FROM USER_TAB_COLUMNS
		WHERE TABLE_NAME=? AND COLUMN_NAME IN (?,?,?)`, name, col, "SELECT", `a"b`).Scan(&n); err != nil {
		return err
	}
	if n != 3 {
		return errGolden
	}
	return nil
}

// Place DDL between a DML marker and ROLLBACK. Observe the catalog and
// marker independently, then recreate an identical table to test identity.
func (f *fixture) ddl(ctx context.Context) (implicit, distinct bool, err error) {
	c, _, err := f.pin(ctx, f.db)
	if err != nil {
		return false, false, err
	}
	defer c.Close()
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback()
	if err = exactlyOne(tx.ExecContext(ctx, "INSERT INTO "+f.locks+" VALUES (3,1)")); err != nil {
		return false, false, err
	}
	name := f.locks + "_DDL"
	create := "CREATE TABLE " + name + " (ID INT PRIMARY KEY)"
	if _, err = tx.ExecContext(ctx, create); err != nil {
		return false, false, err
	}
	created := true
	defer func() {
		if created {
			_, dropErr := f.control.ExecContext(ctx, "DROP TABLE "+name)
			err = errors.Join(err, dropErr)
		}
	}()
	if err = tx.Rollback(); err != nil {
		return false, false, err
	}
	var marker int
	if err = f.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+f.locks+" WHERE ID=3").Scan(&marker); err != nil {
		return false, false, err
	}
	first, err := f.tableID(ctx, name)
	if marker == 0 && errors.Is(err, sql.ErrNoRows) {
		created = false
		if _, err = f.control.ExecContext(ctx, create); err != nil {
			return false, false, err
		}
		created = true
		first, err = f.tableID(ctx, name)
	} else if marker == 1 && err == nil {
		implicit = true
	} else {
		return false, false, errSession
	}
	if err != nil {
		return false, false, err
	}
	// Exercise the same publication primitive used by preparation. The
	// private and final names must refer to one continuous physical table.
	final := name + "_PUBLIC"
	if _, err = f.control.ExecContext(ctx, "ALTER TABLE "+name+" RENAME TO "+final); err != nil {
		return implicit, false, err
	}
	name = final
	if published, e := f.tableID(ctx, name); e != nil || published != first {
		return implicit, false, errors.Join(errSession, e)
	}
	create = "CREATE TABLE " + name + " (ID INT PRIMARY KEY)"
	if _, err = f.control.ExecContext(ctx, "DROP TABLE "+name); err != nil {
		return implicit, false, err
	}
	created = false
	if _, err = f.tableID(ctx, name); !errors.Is(err, sql.ErrNoRows) {
		return implicit, false, errSession
	}
	if _, err = f.control.ExecContext(ctx, create); err != nil {
		return implicit, false, err
	}
	created = true
	second, err := f.tableID(ctx, name)
	return implicit, first > 0 && second > 0 && first != second, err
}
