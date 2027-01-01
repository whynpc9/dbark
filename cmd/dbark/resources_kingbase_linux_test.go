//go:build kingbasees && linux

package main_test

import (
	"os"
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

// Stop a writer after it has been handed a batch. The other worker can
// finish all remaining ranges while the first still owns its source cursor.
func TestKingbaseBackpressure(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and KingbaseES")
	}
	db := pgSource25(t)
	db.SQL(t, `DROP TABLE src.empty25,src."sale""25";
 CREATE TABLE src.wide28(id int PRIMARY KEY, memo varchar(7168) NOT NULL);
 INSERT INTO src.wide28 SELECT i, repeat('x',7168) FROM generate_series(1,16384) i;
 GRANT SELECT ON src.wide28 TO reader25;`)
	d := testkit.StartSQLTarget(t, "kingbasees")
	m := pgMigration(t, db, testkit.BuildTagged(t, "dbark", "kingbasees"), "dbark_probe", d.URL(), d.CAFile)
	kbPressure(t, m, d)
}

func TestSQLServerKingbaseBackpressure(t *testing.T) {
	f, d := sqlToKingbase(t)
	f.db.SQL(t, `USE dbark8
 DROP TABLE dbo.empty25,dbo.[sale"25]
 CREATE TABLE dbo.wide28 (id int PRIMARY KEY, memo varbinary(7168) NOT NULL)
 INSERT dbo.wide28 SELECT TOP (16384) ROW_NUMBER() OVER(ORDER BY (SELECT NULL)),CONVERT(varbinary(7168),REPLICATE('x',7168))
 FROM sys.all_objects a CROSS JOIN sys.all_objects b`)
	kbPressure(t, f.migration(t), d)
}

func kbPressure(t *testing.T, m *migration, d testkit.SQLTarget) {
	t.Helper()
	m.pressure(t, m.db.Kind == "sqlserver", testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults"), kbRelay(t, d),
		func(chunk string) string {
			return kbSQL(t, d, `SELECT count(*),coalesce(sum(row_qty),0),count(*) FILTER(WHERE chunk_id='`+chunk+`') FROM dbark_probe."CHUNK_RECEIPTS";`)
		}, func() string {
			return kbSQL(t, d, "SELECT count(*) FROM dbark_probe.wide28 WHERE octet_length(memo)=7168;")
		})
}
