//go:build dm8

package dm8

import (
	"context"
	"errors"
	"time"
)

// Only used for objects successfully created by this probe.
func (f *fixture) dropProbe(drop string, result *error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := f.checkGuard(ctx)
	if err == nil {
		_, err = f.control.ExecContext(ctx, drop)
	}
	*result = errors.Join(*result, err)
}

func (f *fixture) identityProbe(ctx context.Context) (err error) {
	if err = f.checkGuard(ctx); err != nil {
		return err
	}
	name := f.locks + "_IDENT"
	if _, err = f.control.ExecContext(ctx, "CREATE TABLE "+name+" (ID BIGINT IDENTITY(9007199254740993,1) NOT NULL PRIMARY KEY, V INT)"); err != nil {
		return err
	}
	defer f.dropProbe("DROP TABLE "+name, &err)
	c, _, err := f.pin(ctx, f.db)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err = c.ExecContext(ctx, "SET IDENTITY_INSERT "+name+" ON"); err != nil {
		return err
	}
	insert := "INSERT INTO " + name + " (ID,V) VALUES (?,1)"
	if _, e := f.control.ExecContext(ctx, insert, 4); code(e) != -2723 {
		return errGolden
	}
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, v := range []int64{-1, 0, 9007199254740992} {
		if err = exactlyOne(tx.ExecContext(ctx, insert, v)); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, "SET IDENTITY_INSERT "+name+" OFF"); err != nil {
		return err
	}
	if _, e := c.ExecContext(ctx, insert, 4); code(e) != -2723 {
		return errGolden
	}
	if err = exactlyOne(c.ExecContext(ctx, "INSERT INTO "+name+" (V) VALUES(2)")); err != nil {
		return err
	}
	var count int
	if err = f.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+name+" WHERE (ID IN (-1,0,9007199254740992) AND V=1) OR (ID=9007199254740993 AND V=2)").Scan(&count); err != nil {
		return err
	}
	if count != 4 {
		return errGolden
	}
	return nil
}

func (f *fixture) sequenceProbe(ctx context.Context) (err error) {
	if err = f.checkGuard(ctx); err != nil {
		return err
	}
	name, table := f.locks+"_SEQ", f.locks+"_NEXT"
	if _, err = f.control.ExecContext(ctx, "CREATE SEQUENCE "+name+" START WITH 7 INCREMENT BY 1 MINVALUE -2147483648 MAXVALUE 2147483647 NOCYCLE NOCACHE"); err != nil {
		return err
	}
	defer f.dropProbe("DROP SEQUENCE "+name, &err)
	if _, err = f.control.ExecContext(ctx, "CREATE TABLE "+table+" (ID INT DEFAULT "+quoteColumn(f.endpoint.user)+"."+quoteColumn(name)+".NEXTVAL, V INT)"); err != nil {
		return err
	}
	defer f.dropProbe("DROP TABLE "+table, &err)
	c, _, err := f.pin(ctx, f.db)
	if err != nil {
		return err
	}
	defer c.Close()
	read := func(want int64) error {
		var got int64
		if err := c.QueryRowContext(ctx, "SELECT LAST_NUMBER FROM USER_SEQUENCES WHERE SEQUENCE_NAME=? AND CACHE_SIZE=0 AND CYCLE_FLAG='N'", name).Scan(&got); err != nil {
			return err
		}
		if got != want {
			return errGolden
		}
		return nil
	}
	if err = read(7); err != nil {
		return err
	}
	if _, err = f.control.ExecContext(ctx, "ALTER SEQUENCE "+name+" CURRENT VALUE 83"); err != nil {
		return err
	}
	if err = exactlyOne(c.ExecContext(ctx, "INSERT INTO "+table+" (ID,V) VALUES(NULL,1)")); err != nil {
		return err
	}
	if err = read(83); err != nil {
		return err
	}
	if err = exactlyOne(c.ExecContext(ctx, "INSERT INTO "+table+" (V) VALUES(2)")); err != nil {
		return err
	}
	var count int
	if err = f.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE (V=1 AND ID IS NULL) OR (V=2 AND ID=83)").Scan(&count); err != nil {
		return err
	}
	if count != 2 {
		return errGolden
	}
	return read(84)
}
