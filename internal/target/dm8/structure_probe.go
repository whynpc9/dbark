//go:build dm8

package dm8

import (
	"context"
	"errors"
	"time"
)

// Exercise behavior through DML, including negative cases. Successful DDL
// alone cannot establish the NULL rule or whether an added FK scans old rows.
func (f *fixture) integerStructure(ctx context.Context) (err error) {
	parent, child := f.locks+"_P", f.locks+"_C"
	fk := child + "_FK"
	for _, tc := range []struct{ name, columns string }{
		{parent, `ID INT PRIMARY KEY, A INT, B INT, X INT, Y INT, UNIQUE(A,B)`},
		{child, `ID INT PRIMARY KEY, PID INT, V INT DEFAULT (7), K INT, T INT GENERATED ALWAYS AS (("V"*2)) VIRTUAL NOT NULL,
			CHECK ("T">0), UNIQUE(K)`},
	} {
		if err := f.checkGuard(ctx); err != nil {
			return err
		}
		if _, err := f.control.ExecContext(ctx, "CREATE TABLE "+tc.name+" ("+tc.columns+")"); err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if e := f.checkGuard(cleanup); e != nil {
				err = errors.Join(err, e)
				return
			}
			_, e := f.control.ExecContext(cleanup, "DROP TABLE "+tc.name)
			err = errors.Join(err, e)
		}()
	}
	add := "ALTER TABLE " + child + " ADD CONSTRAINT " + fk + " FOREIGN KEY (PID) REFERENCES " + parent + " (ID) ON DELETE CASCADE ON UPDATE SET NULL"
	for _, tc := range []struct {
		stmt string
		want int32
	}{
		{"CREATE INDEX " + child + "_I ON " + child + "(V DESC,PID)", 0},
		{"CREATE UNIQUE INDEX " + parent + "_I ON " + parent + "(X DESC,Y)", 0},
		{"INSERT INTO " + parent + " VALUES(1,NULL,NULL,NULL,NULL)", 0},
		{"INSERT INTO " + parent + " VALUES(2,NULL,NULL,NULL,NULL)", 0},
		{"INSERT INTO " + parent + " VALUES(3,NULL,7,8,NULL)", 0},
		{"INSERT INTO " + parent + " VALUES(4,NULL,7,NULL,NULL)", -6602},
		{"INSERT INTO " + parent + " VALUES(4,NULL,NULL,8,NULL)", -6602},
		{"INSERT INTO " + child + "(ID,PID) VALUES(1,1)", 0},
		{"INSERT INTO " + child + "(ID,PID) VALUES(2,2)", 0},
		{"INSERT INTO " + child + "(ID,V) VALUES(3,-1)", -6604},
		{"INSERT INTO " + child + "(ID,V) VALUES(3,NULL)", -6609},
		{"INSERT INTO " + child + "(ID,T) VALUES(3,14)", -2030},
		{"INSERT INTO " + child + "(ID,PID) VALUES(3,999)", 0},
		{add, -6607},
		{"DELETE FROM " + child + " WHERE ID=3", 0},
		{add, 0},
		{"INSERT INTO " + child + "(ID,PID) VALUES(3,999)", -6607},
		{"UPDATE " + parent + " SET ID=5 WHERE ID=1", 0},
		{"DELETE FROM " + parent + " WHERE ID=2", 0},
	} {
		if err := f.checkGuard(ctx); err != nil {
			return err
		}
		_, e := f.control.ExecContext(ctx, tc.stmt)
		if tc.want == 0 && e != nil {
			return e
		}
		if tc.want != 0 && code(e) != tc.want {
			return errGolden
		}
	}
	var n int
	if err := f.control.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+child+` WHERE ID=1 AND PID IS NULL AND V=7 AND T=14
		AND NOT EXISTS (SELECT 1 FROM `+child+` WHERE ID=2)`).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return errGolden
	}
	var ddl string
	if err := f.control.QueryRowContext(ctx, `SELECT DBMS_METADATA.GET_DDL('CONSTRAINT',?) FROM DUAL`, fk).Scan(&ddl); err != nil {
		return err
	}
	if ddl != `ALTER TABLE `+quoteColumn(f.endpoint.user)+"."+quoteColumn(child)+" ADD CONSTRAINT "+quoteColumn(fk)+
		` FOREIGN KEY("PID") REFERENCES `+quoteColumn(parent)+`("ID") ON DELETE CASCADE ON UPDATE SET NULL ENABLE;` {
		return errGolden
	}
	return nil
}
