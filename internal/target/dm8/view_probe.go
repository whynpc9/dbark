//go:build dm8

package dm8

import (
	"context"
	"database/sql"
)

// Only the disposable probe creates and drops a trial view. An actual run
// compiles read-only CTEs against its empty approved tables.
func (f *fixture) viewProbe(ctx context.Context) (err error) {
	if err = f.checkGuard(ctx); err != nil {
		return err
	}
	name := f.locks + "_VIEW"
	fields := "(Q,R,A,N)"
	query := `SELECT -7/3,-7%3,CAST((CAST(SUM(ID) AS INT)/NULLIF(COUNT(ID),0)) AS INT),
 CASE WHEN MIN(MARKER) IS NULL OR MAX(MARKER)=0 THEN NULL ELSE 'A'||'B' END FROM ` + f.locks
	rows, err := f.control.QueryContext(ctx, "WITH V"+fields+" AS ("+query+") SELECT * FROM V WHERE 1=0")
	if err != nil {
		return err
	}
	if rows.Next() {
		rows.Close()
		return errGolden
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if _, err = f.control.ExecContext(ctx, "CREATE VIEW "+name+" "+fields+" AS "+query); err != nil {
		return err
	}
	defer f.dropProbe("DROP VIEW "+name, &err)
	var q, r, avg int
	var n sql.NullString
	if err = f.control.QueryRowContext(ctx, "SELECT Q,R,A,N FROM "+name).Scan(&q, &r, &avg, &n); err != nil {
		return err
	}
	if q != -2 || r != -1 || avg != 1 || n.Valid {
		return errGolden
	}
	var count int
	err = f.control.QueryRowContext(ctx, `SELECT COUNT(*) FROM USER_OBJECTS O
 JOIN USER_VIEWS V ON V.VIEW_NAME=O.OBJECT_NAME
 JOIN USER_DEPENDENCIES D ON D.NAME=O.OBJECT_NAME AND D.TYPE='VIEW'
 WHERE O.OBJECT_NAME=? AND O.OBJECT_TYPE='VIEW' AND O.STATUS='VALID'
 AND V.TEXT_LENGTH>0 AND D.REFERENCED_OWNER=USER AND D.REFERENCED_TYPE='TABLE' AND D.REFERENCED_NAME=?`, name, f.locks).Scan(&count)
	if err == nil && count != 1 {
		return errGolden
	}
	return err
}
