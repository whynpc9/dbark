//go:build kingbasees

package main_test

import (
	"os"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func sqlToKingbase(t *testing.T) (crossFixture, testkit.SQLTarget) {
	t.Helper()
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires SQL Server and licensed KingbaseES")
	}
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, `CREATE DATABASE dbark8
GO
USE dbark8
CREATE TABLE dbo.[sale"25] (label nvarchar(40), id bigint NOT NULL PRIMARY KEY, qty int NOT NULL, rank25 smallint, amount decimal(38,8), active bit, bin varbinary(32), token uniqueidentifier, day29 date, clock29 time(7), at29 datetime2(7))
CREATE TABLE dbo.empty25(id smallint NOT NULL PRIMARY KEY)
INSERT INTO dbo.[sale"25] VALUES
(N'中文🧪é  ',-9223372036854775808,-2147483648,-32768,-123456789012345678901234567890.12345678,1,0x00ff0100,'00112233-4455-6677-8899-aabbccddeeff','1582-10-10','23:59:59.999999','0001-01-01 00:00:00.000001'),
('',-1,0,0,0.00000001,0,0x,NULL,'9999-12-31','00:00:00','9999-12-31 23:59:59.999999'),
(NULL,0,1,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL),
(N'NEVER_LOG',9007199254740993,2,-2,123.00000001,1,NULL,NULL,NULL,NULL,NULL),
('last',9223372036854775807,2147483647,32767,999999999999999999999999999999.99999999,0,NULL,NULL,NULL,NULL,NULL)`)
	d := testkit.StartKingbasePrimary(t)
	return sqlKBConfig(db, testkit.BuildTagged(t, "dbark", "kingbasees"), "dbark_probe", d.URL(), d.CAFile), d
}

func sqlKBConfig(db testkit.Database, bin testkit.Binary, ns, dsn, ca string) crossFixture {
	return crossFixture{db: db, bin: bin, sourceDSN: strings.Replace(db.DSN("sa", db.Password), "database=master", "database=dbark8", 1), schema: "dbo", target: "kingbasees", profile: "targets/kingbasees", namespace: ns, dsn: dsn, ca: ca}
}

func TestSQLServerKingbaseBasic(t *testing.T) {
	f, d := sqlToKingbase(t)
	m := f.migration(t)
	f.db.SQL(t, `USE dbark8
ALTER TABLE dbo.[sale"25] ADD rv rowversion, padded char(4), npadded nchar(4), price smallmoney, raw29 binary(4), small29 tinyint
GO
UPDATE dbo.[sale"25] SET padded='a', npadded=N'中', price=-214748.3648, raw29=0xFF, small29=255 WHERE id=-1`)
	rv := f.db.SQL(t, `SELECT LOWER(CONVERT(varchar(16),CONVERT(binary(8),rv),2)) FROM dbark8.dbo.[sale"25] WHERE id=-1`)
	m.crossBasic(t)
	if len(rv) != 16 || kbSQL(t, d, `SELECT encode(rv,'hex') FROM dbark_probe."sale""25" WHERE id=-1 AND octet_length(padded)=4 AND npadded='中   ' AND price=-214748.3648 AND encode(raw29,'hex')='ff000000' AND small29=255`) != rv {
		t.Fatal("rowversion, unsigned, padding or money mismatch")
	}
	m.kbReady(t)
	if kbSQL(t, d, `SELECT count(*) FROM dbark_probe."sale""25" WHERE (id=-9223372036854775808 AND label='中文🧪é  ' AND encode(bin,'hex')='00ff0100' AND token::text='00112233-4455-6677-8899-aabbccddeeff' AND day29='1582-10-10' AND clock29='23:59:59.999999' AND at29='0001-01-01 00:00:00.000001') OR (id=-1 AND label='' AND octet_length(bin)=0) OR (id=0 AND label IS NULL AND bin IS NULL)`) != "3" {
		t.Fatal("native KingbaseES readback")
	}
	t.Run("R-T14", func(t *testing.T) {
		for _, o := range m.plan.Tables() {
			if o.Name != "empty25" {
				continue
			}
			ddl, err := m.plan.CreateTable(o)
			if err != nil {
				t.Fatal(err)
			}
			kbSQL(t, d, "DROP TABLE "+o.TargetName+"; "+ddl)
			m.cli(t, 7, "status", "--run-dir", "run")
			m.cli(t, 7, "verify", "--run-dir", "run")
			return
		}
		t.Fatal("empty table absent")
	})
}

func TestSQLServerKingbaseRecovery(t *testing.T) {
	f, d := sqlToKingbase(t)
	fault := testkit.BuildTagged(t, "dbark", "kingbasees,dbarkfaults")
	kbRecovery(t, f.db, d, f.bin, fault)
	kbOwnership(t, f.db, d, f.bin, fault)
	t.Run("R-T08", func(t *testing.T) {
		m := f.migration(t)
		m.crossApprove(t, m.crossInspect(t))
		kbStandby(t, d, m)
	})
}

func TestPilotSQLServerKingbase(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("run make acceptance ROUTE=sqlserver-kingbasees")
	}
	db := crossSource(t, "sqlserver", "sqlserver-kingbasees")
	d := testkit.StartSQLTarget(t, "kingbasees")
	f := sqlKBConfig(db, testkit.BuildTagged(t, "dbark", "kingbasees"), "dbark_probe", d.URL(), d.CAFile)
	native := func(t *testing.T, route string) {
		if db.SQL(t, readFile(t, pilotDir+route+"-source.sql")) != "1" {
			t.Fatal("native SQL Server golden mismatch")
		}
		if kbSQL(t, d, readFile(t, pilotDir+route+"-target.sql")) != "t" {
			t.Fatal("native golden mismatch")
		}
	}
	handoff := func(t *testing.T, m *migration, r verify.Report) string {
		state := m.openKBWrites(t, d, r)
		for i, want := range []string{"704|33", "705|33"} {
			if i == 1 {
				m.cli(t, 7, "resume", "--run-dir", "run")
				m.cli(t, 7, "verify", "--run-dir", "run")
				m.cli(t, 3, "cleanup", "--run-dir", "run")
			}
			if kbSQL(t, d, `INSERT INTO dbark_probe.bill29(acct,units,price) VALUES(7,3,11) RETURNING id,extended;`) != want {
				t.Fatal("new application write failed")
			}
		}
		if kbSQL(t, d, `SELECT count(*) FROM dbark_probe.bill29; SELECT job_state FROM dbark_probe."MIGRATION_JOBS";`) != "5\nWRITES_OPEN" {
			t.Fatal("run changed application writes")
		}
		return state
	}
	f.pilot(t, []config.StructureApproval{{Action: "accept_nulls"}}, native, handoff)
}

func TestSQLServerKingbasePackage(t *testing.T) {
	f, d := sqlToKingbase(t)
	f.db.SQL(t, `USE dbark8
CREATE TABLE dbo.heap28(n int,memo nvarchar(40))
INSERT dbo.heap28 VALUES (1,'NEVER_LOG'),(1,'NEVER_LOG'),(NULL,NULL),(NULL,NULL),(8,''),(8,'')`)
	m := f.migration(t)
	m.crossApprove(t, m.crossInspect(t))
	kbPackage(t, d, m, "DROP DATABASE dbark8")
}

func TestSQLServerKingbaseSpool(t *testing.T) {
	f, d := sqlToKingbase(t)
	f.db.SQL(t, `USE dbark8
DROP TABLE dbo.[sale"25],dbo.empty25
CREATE TABLE dbo.heap28(n int,memo nvarchar(40))
INSERT dbo.heap28 VALUES (4,'NEVER_LOG'),(4,'NEVER_LOG'),(NULL,NULL),(NULL,NULL),(8,'')`)
	kbSpool(t, f.db, d, f.bin)
}

func TestSQLServerKingbaseVerification(t *testing.T) {
	f, d := sqlToKingbase(t)
	kbVerification(t, f.db, d, f.bin)
}

func TestSQLServerKingbaseGates(t *testing.T) {
	f, _ := sqlToKingbase(t)
	db := f.db
	db.SQL(t, `USE dbark8
CREATE TABLE dbo.public29(id int PRIMARY KEY, stamp datetime2(7), label nvarchar(10), rv rowversion, amount decimal(38,38))
INSERT dbo.public29(id,stamp,label,amount) VALUES(1,NULL,NULL,0.00000000000000000000000000000000000001)`)
	t.Run("values", func(t *testing.T) {
		f.rejectValues(t, "UPDATE dbark8.dbo.public29 SET ", "stamp=NULL,label=NULL", map[string]string{"clock": "stamp='2024-01-01T00:00:00.0000001'", "nul": "label=N'A'+NCHAR(0)+N'B'"})
	})
	db.SQL(t, `USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
GO
CREATE VIEW dbo.review29 AS WITH items AS (SELECT id FROM dbo.public29) SELECT id FROM items`)
	t.Run("contracts", f.checkOverrides)
	db.SQL(t, `USE dbark8
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
SET ANSI_PADDING ON
SET ANSI_WARNINGS ON
SET ARITHABORT ON
SET CONCAT_NULL_YIELDS_NULL ON
SET NUMERIC_ROUNDABORT OFF
GO
CREATE SCHEMA other29
GO
CREATE SCHEMA outside29
GO
CREATE FUNCTION outside29.bias29(@x INT) RETURNS INT AS BEGIN RETURN @x+1 END
GO
CREATE TABLE other29.public29(id int PRIMARY KEY)
CREATE TABLE dbo.bad29(id int PRIMARY KEY,qty int CONSTRAINT def29 DEFAULT (outside29.bias29(1)), label varchar(20) COLLATE Latin1_General_100_CI_AI,CONSTRAINT uses29 CHECK(outside29.bias29(qty)>0))
CREATE UNIQUE INDEX partial29 ON dbo.bad29(label,qty) WHERE qty>0
ALTER TABLE dbo.bad29 WITH NOCHECK ADD CONSTRAINT old29 CHECK(qty>0)
CREATE TABLE dbo.unsupported29(id int PRIMARY KEY, zone29 datetimeoffset, txt nvarchar(max))
CREATE SEQUENCE dbo.down29 AS int START WITH 100 INCREMENT BY -1 NO CACHE
CREATE SEQUENCE dbo.cycle29 AS int START WITH 1 INCREMENT BY 1 CYCLE NO CACHE
CREATE SEQUENCE dbo.step29 AS int START WITH 1 INCREMENT BY 2 NO CACHE
CREATE SEQUENCE dbo.shared29 AS int START WITH 1 INCREMENT BY 1 NO CACHE
CREATE TABLE dbo.a29(id int PRIMARY KEY CONSTRAINT aa29 DEFAULT NEXT VALUE FOR dbo.shared29)
CREATE TABLE dbo.b29(id int PRIMARY KEY CONSTRAINT bb29 DEFAULT NEXT VALUE FOR dbo.shared29)
GO
CREATE VIEW dbo.function29 AS SELECT id,outside29.bias29(id) AS cost FROM dbo.bad29`)
	t.Run("objects", func(t *testing.T) {
		f.rejectObjects(t, catalog.Key{Schema: "outside29", Kind: "sql_scalar_function", Name: "bias29"}, map[string]string{
			"dbo.public29": "name_collision", "other29.public29": "name_collision", "dbo.partial29": "filtered_index",
			"dbo.unsupported29": "unsupported", "dbo.down29": "increment", "dbo.step29": "increment", "dbo.shared29": "shared", "dbo.cycle29": "cyclic",
		})
	})
	db.SQL(t, `CREATE LOGIN reader29 WITH PASSWORD='`+db.Password+`'
GO
USE dbark8
CREATE USER reader29 FOR LOGIN reader29
GRANT SELECT ON dbo.empty25 TO reader29`)
	f.sourceDSN = strings.Replace(db.DSN("reader29", db.Password), "database=master", "database=dbark8", 1)
	t.Run("gaps", f.rejectGaps)
}
