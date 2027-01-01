//go:build dm8

package main_test

import (
	"os"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/faultproxy"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
)

func pgToDM8(t *testing.T) (crossFixture, testkit.DM8) {
	t.Helper()
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and DM8")
	}
	db := testkit.StartDatabase(t, "postgresql")
	db.SQL(t, `CREATE ROLE reader25 LOGIN PASSWORD '`+db.Password+`';
GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO reader25;
CREATE SCHEMA src;
CREATE TABLE src."order""line]s" (tag varchar(50), "a]b" bigint PRIMARY KEY, amount numeric(38,8), n int, active boolean, bin bytea, token uuid, clock29 time(6), at29 timestamp(6), utc29 timestamptz(6),note varchar(32));
CREATE TABLE src.empty8(id int PRIMARY KEY);
INSERT INTO src."order""line]s" VALUES
('中文🧪  ',-9223372036854775808,-123456789012345678901234567890.12345678,-2147483648,true,'\x00ff0100','00112233-4455-6677-8899-aabbccddeeff','23:59:59.999999','0001-01-01 00:00:00.000001','2020-02-29 01:00:00.123456+05:45','NEVER_LOG'),
('',-3,1.00000001,0,false,'\x',NULL,'00:00:00','9999-12-31 23:59:59.999999',NULL,''),
(NULL,0,NULL,2147483647,NULL,NULL,NULL,NULL,NULL,NULL,NULL),
('four',9007199254740993,0,0,true,NULL,NULL,NULL,NULL,NULL,'digits'),
('five',9223372036854775807,19.99,3,false,NULL,NULL,NULL,NULL,NULL,'end');
GRANT USAGE ON SCHEMA src TO reader25;
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;`)
	d := testkit.StartDM8(t)
	dsn, ca := d.Gateway(t)
	return crossFixture{db: db, bin: testkit.BuildTagged(t, "dbark", "dm8"), sourceDSN: db.DSN("reader25", db.Password), schema: "src", target: "dm8", profile: "dm8/gateway", namespace: "DBARK_PROBE", dsn: dsn, ca: ca}, d
}

func TestPostgresDM8Basic(t *testing.T) {
	f, d := pgToDM8(t)
	m := f.migration(t)
	f.db.SQL(t, `UPDATE src."order""line]s" SET tag='Z',"a]b"=101 WHERE "a]b"=9223372036854775807;
UPDATE src."order""line]s" SET tag='a' WHERE "a]b"=9007199254740993;`)
	m.crossBasic(t)
	t.Run("opposite_order", func(t *testing.T) {
		if f.db.SQL(t, `SELECT string_agg(tag,'' ORDER BY tag) FROM src."order""line]s" WHERE tag IN ('a','Z');`) != "aZ" {
			t.Fatal("PG ordering")
		}
		d.AssertSQL(t, `(SELECT LISTAGG("tag",'') WITHIN GROUP (ORDER BY "tag") FROM DBARK_PROBE."order""line]s" WHERE "tag" IN ('a','Z'))='Za'`)
	})
	for _, tc := range []struct{ name, change, restore string }{
		{"extra_row", `INSERT INTO DBARK_PROBE."order""line]s"("a]b") VALUES(9007199254740994);`, `DELETE FROM DBARK_PROBE."order""line]s" WHERE "a]b"=9007199254740994;`},
		{"same_count", `UPDATE DBARK_PROBE."order""line]s" SET "tag"='A' WHERE "a]b"=9007199254740993;`, `UPDATE DBARK_PROBE."order""line]s" SET "tag"='a' WHERE "a]b"=9007199254740993;`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.Admin(t, tc.change+"\nCOMMIT;")
			if r := m.verify(t, 6); r.Status != "BLOCKED" || r.Coverage.Matched != 1 || m.status(t).Status != "BLOCKED" {
				t.Fatal("undetected content drift")
			}
			d.Admin(t, tc.restore+"\nCOMMIT;")
			m.verify(t, 0)
		})
	}
	for _, test := range []struct{ name, predicate string }{
		{"unicode", `"a]b"=-9223372036854775808 AND LENGTHB("tag")=12`},
		{"binary", `"a]b"=-9223372036854775808 AND RAWTOHEX("bin")='00FF0100' AND RAWTOHEX("token")='00112233445566778899AABBCCDDEEFF'`},
		{"clock", `"a]b"=-9223372036854775808 AND TO_CHAR("clock29",'HH24:MI:SS.FF6')='23:59:59.999999' AND TO_CHAR("utc29",'YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM')='2020-02-28 19:15:00.123456 +00:00'`},
		{"empty", `"a]b"=-3 AND "tag" IS NOT NULL AND LENGTHB('A'||"tag"||'A')=2 AND "bin" IS NOT NULL AND LENGTH('A'||RAWTOHEX("bin")||'A')=2`},
		{"null", `"a]b"=0 AND "tag" IS NULL AND "bin" IS NULL`},
	} {
		t.Run(test.name, func(t *testing.T) {
			d.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."order""line]s" WHERE `+test.predicate+")")
		})
	}
}

func TestPostgresDM8Recovery(t *testing.T) {
	f, d := pgToDM8(t)
	source := f.migration(t)
	fault := testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	dmRecovery(t, d, source, fault)
	for _, id := range []string{"R-T18", "R-T19"} {
		t.Run(id, func(t *testing.T) {
			c := isolated(t, d, source, "DBARK_CHANGE"+id[3:])
			proxy, err := faultproxy.Start(t.Context(), c.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			c.disrupt(t, fault, "after_claim", "kill", proxy)
			c.approveResume(t)
			if id == "R-T18" {
				writeFile(t, c.file("freeze.json"), []byte(strings.Replace(c.proof, `"writes_stopped":true`, `"writes_stopped":false`, 1)))
				c.cli(t, 3, "resume", "--run-dir", "run")
				writeFile(t, c.file("freeze.json"), []byte(c.proof))
			} else {
				const facts = `SELECT count(*),max("a]b") FROM src."order""line]s";`
				before := f.db.SQL(t, facts)
				f.db.SQL(t, `UPDATE src."order""line]s" SET n=42 WHERE "a]b"=0;`)
				if f.db.SQL(t, facts) != before {
					t.Fatal("count or max changed")
				}
				c.cli(t, 7, "resume", "--run-dir", "run")
				f.db.SQL(t, `UPDATE src."order""line]s" SET n=2147483647 WHERE "a]b"=0;`)
			}
			if _, err := os.Stat(c.file("run/source-interrupted")); err != nil {
				t.Fatal("missing continuity marker")
			}
			c.cli(t, 3, "resume", "--run-dir", "run")
			c.visible(t, false)
		})
	}
	dmOwnership(t, d, source, fault)
}

func TestPilotPostgresDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make acceptance ROUTE=postgresql-dm8")
	}
	db := crossSource(t, "postgresql", "postgresql-dm8")
	db.SQL(t, `CREATE ROLE reader25 LOGIN PASSWORD '`+db.Password+`';
GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO reader25;
GRANT USAGE ON SCHEMA src TO reader25;
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA src TO reader25;`)
	d := testkit.StartDM8(t)
	dsn, ca := d.Gateway(t)
	f := crossFixture{db: db, bin: testkit.BuildTagged(t, "dbark", "dm8"), sourceDSN: db.DSN("reader25", db.Password), schema: "src", target: "dm8", profile: "dm8/gateway", namespace: "DBARK_PROBE", dsn: dsn, ca: ca}
	native := func(t *testing.T, route string) {
		if db.SQL(t, readFile(t, pilotDir+route+"-source.sql")) != "t" {
			t.Fatal("native source golden mismatch")
		}
		d.AssertSQL(t, readFile(t, pilotDir+route+"-target.sql"))
	}
	handoff := func(t *testing.T, m *migration, r verify.Report) string {
		state := openDMWrites(t, m, d, r)
		const insert = `INSERT INTO DBARK_PROBE."bill29"("acct","units","price") VALUES(7,3,11);
COMMIT;`
		d.Admin(t, insert)
		for _, cmd := range []string{"resume", "verify", "cleanup"} {
			m.cli(t, 7, cmd, "--run-dir", "run")
		}
		d.Admin(t, insert)
		d.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."lines29" WHERE "id" IN (704,705) AND "extended"=33)=2
        AND EXISTS(SELECT 1 FROM DBARK_PROBE.MIGRATION_JOBS WHERE JOB_STATE='WRITES_OPEN')`)
		return state
	}
	f.pilot(t, []config.StructureApproval{{Action: "accept_nulls"}, {Action: "virtualize", Column: 5}}, native, handoff)
}

func TestPostgresDM8Package(t *testing.T) {
	f, d := pgToDM8(t)
	f.db.SQL(t, `CREATE TABLE src.heap28(n int,memo varchar(40));
 INSERT INTO src.heap28 VALUES (1,'NEVER_LOG'),(1,'NEVER_LOG'),(NULL,NULL),(NULL,NULL),(8,''),(8,'');
 GRANT SELECT ON src.heap28 TO reader25;`)
	m := f.migration(t)
	m.crossApprove(t, m.crossInspect(t))
	m.packageProof(t, "DROP SCHEMA src CASCADE;", func(t *testing.T) {
		d.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_TABLES WHERE OWNER='DBARK_PROBE')`)
	})
	d.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."heap28")=6 AND (SELECT COUNT(*) FROM DBARK_PROBE."heap28" WHERE "memo"='NEVER_LOG')=2`)
	m.scanPilot(t)
}

func TestPostgresDM8Verification(t *testing.T) {
	f, d := pgToDM8(t)
	m := f.migration(t)
	m.bin = testkit.BuildTagged(t, "dbark", "dm8,dbarkfaults")
	m.crossApprove(t, m.crossInspect(t))
	dmEOF(t, d, m)
}

func TestPostgresDM8Gates(t *testing.T) {
	f, _ := pgToDM8(t)
	db := f.db
	db.SQL(t, `CREATE TABLE src.public29(id int PRIMARY KEY, stamp timestamptz(6), clock29 time(6), label text, amount numeric(38,38), bytes29 bytea);
INSERT INTO src.public29(id) VALUES(1);
GRANT SELECT ON src.public29 TO reader25;`)
	t.Run("values", func(t *testing.T) {
		f.rejectValues(t, "UPDATE src.public29 SET ", "stamp=NULL,clock29=NULL,label=NULL,amount=NULL,bytes29=NULL", map[string]string{
			"endofday": "clock29='24:00:00'", "calendar": "stamp='1582-10-10 12:00:00+00'", "era": "stamp='10000-01-01 12:00:00+00'",
			"text": "label=repeat('x',2001)", "decimal": "amount='NaN'", "binary": "bytes29=decode(repeat('ff',7801),'hex')",
		})
	})
	db.SQL(t, `CREATE VIEW src.review29 AS WITH items AS (SELECT id FROM src.public29) SELECT id FROM items;
GRANT SELECT ON src.review29 TO reader25;`)
	t.Run("contracts", f.checkOverrides)
	db.SQL(t, `CREATE SCHEMA other29;
CREATE SCHEMA outside29;
CREATE FUNCTION outside29.bias29() RETURNS integer LANGUAGE SQL IMMUTABLE AS 'SELECT 1';
CREATE TABLE other29.public29(id int PRIMARY KEY);
CREATE TABLE src."Fold29"(id int PRIMARY KEY);
CREATE TABLE src.fold29(id int PRIMARY KEY);
CREATE TABLE src.bad29(id int PRIMARY KEY,qty int DEFAULT outside29.bias29(),label varchar(20),CONSTRAINT uses29 CHECK(qty>outside29.bias29()));
CREATE UNIQUE INDEX partial29 ON src.bad29(label,qty) WHERE qty>0;
ALTER TABLE src.bad29 ADD CONSTRAINT old29 CHECK(qty>0) NOT VALID;
CREATE TABLE src.unsupported29(id int PRIMARY KEY, num numeric(39,1),doc jsonb, open29 numeric);
CREATE SEQUENCE src.down29 AS int START WITH 100 INCREMENT BY -1 MAXVALUE 100;
CREATE SEQUENCE src.cycle29 AS int START WITH 1 INCREMENT BY 1 CYCLE;
CREATE SEQUENCE src.step29 AS int START WITH 1 INCREMENT BY 2;
CREATE SEQUENCE src.shared29 AS int START WITH 1 INCREMENT BY 1;
CREATE TABLE src.a29(id int PRIMARY KEY DEFAULT nextval('src.shared29'));
CREATE TABLE src.b29(id int PRIMARY KEY DEFAULT nextval('src.shared29'));
CREATE VIEW src.function29 AS SELECT id,outside29.bias29() AS cost FROM src.bad29;
GRANT USAGE ON SCHEMA outside29,other29 TO reader25;
GRANT SELECT ON ALL TABLES IN SCHEMA src,other29 TO reader25;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA src TO reader25;`)
	t.Run("objects", func(t *testing.T) {
		f.rejectObjects(t, catalog.Key{Schema: "outside29", Kind: "routine", Name: "bias29()"}, map[string]string{
			"src.public29": "name_collision", "other29.public29": "name_collision", "src.Fold29": "name_collision", "src.fold29": "name_collision", "src.partial29": "filtered",
			"src.unsupported29": "_type", "src.down29": "increment", "src.step29": "sequence_domain", "src.shared29": "sequence_domain", "src.cycle29": "cyclic",
		})
	})
	db.SQL(t, `ALTER TABLE src.empty8 ENABLE ROW LEVEL SECURITY;
REVOKE SELECT ON src."order""line]s" FROM reader25;`)
	t.Run("gaps", f.rejectGaps)
}

func TestPostgresDM8Hierarchy(t *testing.T) {
	f, d := pgToDM8(t)
	f.db.SQL(t, `DROP TABLE src."order""line]s",src.empty8;
CREATE TABLE src.root29(id int PRIMARY KEY) PARTITION BY RANGE(id);
CREATE TABLE src.lo29 PARTITION OF src.root29 FOR VALUES FROM (0) TO (10);
CREATE TABLE src.hi29 PARTITION OF src.root29 FOR VALUES FROM (10) TO (20);
INSERT INTO src.root29 VALUES(2),(4),(11);
CREATE TABLE src.left29(x int);
CREATE TABLE src.right29(y int);
CREATE TABLE src.both29(z int) INHERITS(src.left29,src.right29);
INSERT INTO src.left29 VALUES(7);
INSERT INTO src.both29 VALUES(1,2,3),(1,2,3),(NULL,NULL,NULL);
CREATE TABLE src.scaled29(id int primary key, rounded numeric(5,-2), tiny numeric(3,6));
INSERT INTO src.scaled29 VALUES(1,-1234500,0.000123);
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;`)
	m := f.migration(t)
	inv := m.crossInspect(t)
	var changes []config.StructureApproval
	add := func(name, action string, ordinal int) {
		id := catalog.Key{Schema: "src", Kind: "table", Name: name}.ID(inv.Source)
		changes = append(changes, config.StructureApproval{ObjectID: id, Action: action, Column: ordinal, Approval: config.Approval{Ref: "CROSS-29"}})
	}
	for _, name := range []string{"root29", "lo29", "hi29", "left29", "right29", "both29"} {
		add(name, "flatten_hierarchy", 0)
	}
	add("scaled29", "remap_numeric", 2)
	add("scaled29", "remap_numeric", 3)
	m.crossApprove(t, inv, changes...)
	m.capture(t, "capture.json", 0)
	m.cli(t, 0, m.applyArgs("run")...)
	m.planForResume(t)
	m.cli(t, 0, "verify", "--level", "full", "--run-dir", "run")
	if !m.liveStatus(t).ReadyForCutover {
		t.Fatal("incomplete flattened hierarchy")
	}
	d.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_PROBE."root29")=0 AND
(SELECT COUNT(*) FROM DBARK_PROBE."lo29")=2 AND
(SELECT COUNT(*) FROM DBARK_PROBE."hi29")=1 AND
(SELECT COUNT(*) FROM DBARK_PROBE."left29")=1 AND
(SELECT COUNT(*) FROM DBARK_PROBE."right29")=0 AND
(SELECT COUNT(*) FROM DBARK_PROBE."both29")=3 AND
(SELECT COUNT(*) FROM DBARK_PROBE."both29" WHERE "x"=1 AND "y"=2 AND "z"=3)=2 AND
EXISTS(SELECT 1 FROM DBARK_PROBE."scaled29" WHERE "rounded"=-1234500 AND "tiny"=0.000123)`)
}
