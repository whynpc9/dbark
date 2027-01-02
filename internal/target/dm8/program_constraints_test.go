//go:build dm8

package dm8

import (
	"strconv"
	"testing"

	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Measure the driver's native codes independently of the procedure runner.
// The runner still rejects fixture schemas with foreign keys or checks.
func TestProgramConstraintCodesDM8(t *testing.T) {
	db := testkit.StartDM8(t)
	db.PreparePrograms(t)
	dsn, root := db.Gateway(t)
	box, _ := db.ProgramURLs(dsn)
	e, err := parseEndpoint(box, root)
	if err != nil || e.user != "DBARK_SANDBOX" {
		t.Fatal("missing disposable sandbox")
	}
	pool := e.pool()
	defer pool.Close()
	ctx := t.Context()
	c, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal("sandbox session failed")
	}
	defer c.Close()
	for _, ddl := range []string{
		"CREATE TABLE D38_PARENT (K INT PRIMARY KEY)",
		`CREATE TABLE D38_CHILD (K INT PRIMARY KEY, P INT NOT NULL, U INT NOT NULL, V INT NOT NULL,
			UNIQUE (U), CHECK (V > 0), FOREIGN KEY (P) REFERENCES D38_PARENT(K))`,
		"INSERT INTO D38_PARENT VALUES (1)",
		"INSERT INTO D38_CHILD VALUES (1,1,1,1)",
	} {
		if _, err := c.ExecContext(ctx, ddl); err != nil {
			t.Fatal("constraint fixture failed")
		}
	}
	for i, tc := range []struct{ name, stmt, code string }{
		{"primary", "INSERT INTO D38_CHILD VALUES (1,1,2,1)", "-6602"},
		{"unique", "INSERT INTO D38_CHILD VALUES (2,1,1,1)", "-6602"},
		{"not_null_insert", "INSERT INTO D38_CHILD VALUES (2,1,2,NULL)", "-6609"},
		{"not_null_update", "UPDATE D38_CHILD SET V=NULL", "-6609"},
		{"check_insert", "INSERT INTO D38_CHILD VALUES (2,1,2,-1)", "-6604"},
		{"check_update", "UPDATE D38_CHILD SET V=-1", "-6604"},
		{"foreign_insert", "INSERT INTO D38_CHILD VALUES (2,2,2,1)", "-6607"},
		{"foreign_update", "UPDATE D38_CHILD SET P=2", "-6607"},
		{"foreign_delete", "DELETE FROM D38_PARENT", "-6607"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "D38_CONSTRAINT_" + strconv.Itoa(i)
			if _, err := c.ExecContext(ctx, "CREATE PROCEDURE "+name+" AS BEGIN "+tc.stmt+"; END;"); err != nil {
				t.Fatal("procedure fixture failed")
			}
			for _, stmt := range []string{tc.stmt, "BEGIN " + name + "(); END;"} {
				_, err := c.ExecContext(ctx, stmt)
				f := programProcedureFailure(err)
				if f == nil || f.Code != tc.code || f.Category != difftest.Constraint || f.Message != "" {
					t.Fatal("missing, unclassified or disclosing constraint error")
				}
				var parents, children, original int
				err = c.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM D38_PARENT),
					(SELECT COUNT(*) FROM D38_CHILD),
					(SELECT COUNT(*) FROM D38_CHILD WHERE K=1 AND P=1 AND U=1 AND V=1) FROM DUAL`).Scan(&parents, &children, &original)
				if err != nil || parents != 1 || children != 1 || original != 1 {
					t.Fatal("rejected write changed the fixture")
				}
			}
		})
	}
}
