//go:build oceanbase

package main_test

import (
	"crypto/rand"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

// Share only a disposable server and the binaries within a route.
// Every test owns a distinct database, login, run and approval.
type oceanSuite struct {
	target     testkit.SQLTarget
	source     string
	bin, fault testkit.Binary
}

func (s oceanSuite) fixture(t *testing.T, db testkit.Database) crossFixture {
	t.Helper()
	d := s.target
	ns := "m30" + strings.ToLower(rand.Text()[:14])
	pw := "Db3" + rand.Text()
	user := "'" + ns + "'@'%'"
	d.Admin(t, "CREATE DATABASE "+ns+" CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;\n"+
		"CREATE USER "+user+" IDENTIFIED BY '"+pw+"';\n"+
		"GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,ALTER,INDEX,REFERENCES,CREATE VIEW,SHOW VIEW ON "+ns+".* TO "+user+";\n"+
		"GRANT SELECT ON oceanbase.DBA_OB_TENANTS TO "+user+";\n"+
		"GRANT SELECT ON oceanbase.DBA_OBJECTS TO "+user+";\n"+
		"GRANT SELECT ON oceanbase.DBA_SEQUENCES TO "+user+";\n"+
		"GRANT SELECT ON oceanbase.GV$OB_TRANSACTION_SCHEDULERS TO "+user+";")
	u := url.URL{Scheme: "oceanbase", Host: d.Address, Path: "/" + ns, User: url.UserPassword(ns+"@dbark_t", pw)}
	schema, src := "src", db.DSN("reader25", db.Password)
	if s.source == "sqlserver" {
		schema, src = "dbo", strings.Replace(db.DSN("sa", db.Password), "database=master", "database=dbark8", 1)
	}
	return crossFixture{db: db, bin: s.bin, sourceDSN: src, schema: schema, target: "oceanbase_mysql", profile: "targets/oceanbase_mysql", namespace: ns, dsn: u.String(), ca: d.CAFile}
}

func (s oceanSuite) sql(t *testing.T, f crossFixture, query string) string {
	t.Helper()
	return s.target.Admin(t, "USE "+f.namespace+";\nSET NAMES utf8mb4 COLLATE utf8mb4_bin;\nSET sql_mode='ANSI_QUOTES,STRICT_ALL_TABLES';\n"+query+";\n")
}

func (s oceanSuite) sourceDB(t *testing.T) testkit.Database {
	t.Helper()
	db := testkit.StartDatabase(t, s.source)
	if s.source == "sqlserver" {
		db.SQL(t, `CREATE DATABASE dbark8
GO
USE dbark8
CREATE TABLE dbo.sale30(label nvarchar(40), id bigint NOT NULL PRIMARY KEY, qty int NOT NULL, rank30 smallint, amount decimal(38,8), active bit, bin varbinary(32), token uniqueidentifier, day30 date, clock30 time(7), at30 datetime2(7), zone30 datetimeoffset(7))
CREATE TABLE dbo.empty30(id smallint NOT NULL PRIMARY KEY)
INSERT INTO dbo.sale30 VALUES
(N'中文🧪é  ',-9223372036854775808,-2147483648,-32768,-123456789012345678901234567890.12345678,1,0x00ff0100,'00112233-4455-6677-8899-aabbccddeeff','1582-10-10','23:59:59.999999','1000-01-01 00:00:00.000001','0001-01-02 00:00:00.1234567 -14:00'),
('',-1,0,0,0.00000001,0,0x,NULL,'9999-12-31','00:00:00','9999-12-31 23:59:59.999999','2020-02-29 01:00:00.1234567 +05:45'),
(NULL,0,1,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL),
(N'a',9007199254740993,2,-2,123.00000001,1,NULL,NULL,NULL,NULL,NULL,NULL),
('Z',9223372036854775807,2147483647,32767,999999999999999999999999999999.99999999,0,NULL,NULL,NULL,NULL,NULL,NULL)`)
	} else {
		db.SQL(t, `CREATE ROLE reader25 LOGIN PASSWORD '`+db.Password+`';
GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO reader25;
CREATE SCHEMA src;
CREATE TABLE src.sale30(label varchar(40), id bigint PRIMARY KEY, qty int NOT NULL, rank30 smallint, amount numeric(65,30), active boolean, bin bytea, token uuid, note text, clock30 time(6), at30 timestamp(6), zone30 timestamptz(6));
CREATE TABLE src.empty30(id smallint PRIMARY KEY);
INSERT INTO src.sale30 VALUES
('中文🧪é  ',-9223372036854775808,-2147483648,-32768,-12345678901234567890123456789012345.123456789012345678901234567890,true,'\x00ff0100','00112233-4455-6677-8899-aabbccddeeff','NEVER_LOG','23:59:59.999999','1000-01-01 00:00:00.000001','2020-02-29 01:00:00.123456+05:45'),
('',-1,0,0,0.00000001,false,'\x',NULL,'','00:00:00','9999-12-31 23:59:59.999999',NULL),
(NULL,0,1,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL),
('a',9007199254740993,2,-2,123.00000001,true,NULL,NULL,NULL,NULL,NULL,NULL),
('Z',9223372036854775807,2147483647,32767,99999999999999999999999999999999999.999999999999999999999999999999,false,NULL,NULL,NULL,NULL,NULL,NULL);
GRANT USAGE ON SCHEMA src TO reader25;
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;`)
	}
	return db
}

func TestSQLServerOceanBase(t *testing.T) { oceanTests(t, "sqlserver") }
func TestPostgresOceanBase(t *testing.T)  { oceanTests(t, "postgresql") }

func oceanTests(t *testing.T, source string) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_OCEANBASE_INTEGRATION") != "1" {
		t.Skip("requires both live endpoints")
	}
	s := oceanSuite{testkit.StartSQLTarget(t, "oceanbase_mysql"), source, testkit.BuildTagged(t, "dbark", "oceanbase"), testkit.BuildTagged(t, "dbark", "oceanbase,dbarkfaults")}
	t.Run("Basic", s.basic)
	t.Run("Recovery", s.recovery)
	t.Run("Spool", s.spool)
	t.Run("Package", s.offline)
	t.Run("Pilot", s.pilot)
	t.Run("Verification", s.verification)
	t.Run("Backpressure", s.backpressure)
	t.Run("Gates", s.gates)
	if source == "postgresql" {
		t.Run("Hierarchy", s.hierarchy)
	}
}

func (s oceanSuite) basic(t *testing.T) {
	f := s.fixture(t, s.sourceDB(t))
	m := f.migration(t)
	if s.source == "sqlserver" {
		f.db.SQL(t, `USE dbark8
ALTER TABLE dbo.sale30 ADD rv rowversion, padded char(4),npadded nchar(4), price smallmoney, raw30 binary(4), small30 tinyint
GO
UPDATE dbo.sale30 SET padded='a',npadded=N'中', price=-214748.3648,raw30=0xff,small30=255 WHERE id=-1`)
	}
	m.yaml = strings.Replace(m.yaml, "workers: 1", "workers: 3", 1)
	m.crossBasic(t)
	if !m.liveStatus(t).ReadyForCutover {
		t.Fatal("status did not confirm verification")
	}
	if s.sql(t, f, `SELECT COUNT(*) FROM sale30 WHERE
	(id=-9223372036854775808 AND HEX(label)=HEX('中文🧪é  ') AND active=1 AND HEX(bin)='00FF0100' AND HEX(token)='00112233445566778899AABBCCDDEEFF' AND at30='1000-01-01 00:00:00.000001' AND clock30='23:59:59.999999') OR
	(id=-1 AND OCTET_LENGTH(label)=0 AND active=0 AND OCTET_LENGTH(bin)=0) OR
	(id=0 AND label IS NULL AND active IS NULL AND bin IS NULL)`) != "3" {
		t.Fatal("native scalar readback")
	}
	if s.source == "sqlserver" {
		rv := f.db.SQL(t, "SELECT CONVERT(varchar(16),CONVERT(binary(8),rv),2) FROM dbark8.dbo.sale30 WHERE id=-1")
		if len(rv) != 16 || s.sql(t, f, `SELECT HEX(rv) FROM sale30 WHERE id=-1 AND OCTET_LENGTH(padded)=4 AND CHAR_LENGTH(npadded)=4 AND small30=255 AND HEX(raw30)='FF000000' AND price=-214748.3648 AND zone30='2020-02-29T01:00:00.1234567+05:45'`) != rv ||
			s.sql(t, f, `SELECT COUNT(*) FROM sale30 WHERE id=-9223372036854775808 AND day30='1582-10-10' AND zone30='0001-01-02T00:00:00.1234567-14:00' AND amount=-123456789012345678901234567890.12345678`) != "1" {
			t.Fatal("native SQL Server value check")
		}
	} else if s.sql(t, f, `SELECT COUNT(*) FROM sale30 WHERE id=-9223372036854775808 AND zone30='2020-02-28 19:15:00.123456' AND amount=-12345678901234567890123456789012345.123456789012345678901234567890`) != "1" {
		t.Fatal("native PostgreSQL value check")
	}
	t.Run("R-T14", func(t *testing.T) {
		// Even an exact clone with the original embedded marker must fail.
		s.sql(t, f, "CREATE TABLE clone30 LIKE empty30; DROP TABLE empty30; RENAME TABLE clone30 TO empty30")
		m.cli(t, 7, "status", "--run-dir", "run")
		m.cli(t, 7, "verify", "--run-dir", "run")
	})
}
