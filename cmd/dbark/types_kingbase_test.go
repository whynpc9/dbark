//go:build kingbasees

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/value"
	"github.com/whynpc9/dbark/internal/verify"
)

// F01-F03, F07. Neither the expected native values nor the physical row
// counts are produced by the migration's projection or hashing functions.
func TestPostgresKingbaseTypes(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("requires PostgreSQL and licensed KingbaseES")
	}
	db := pgSource25(t)
	db.SQL(t, `CREATE TABLE src.types26(
 id int PRIMARY KEY, wide numeric(80,24), rounded numeric(5,-2), tiny numeric(3,6), n numeric,
 local_ts timestamp(6), instant timestamptz, clock_time time(6), bin bytea, guid uuid, txt text, flag boolean, j json, jb jsonb);
INSERT INTO src.types26 VALUES
(1,123456789012345678901234567890123456789.123456789012345678901200,-1234500,0.000123, 'NaN',
 '0001-01-01 00:00:00.001 BC','2024-03-01 07:59:59.000001+08','24:00:00',
 decode('0001ff00','hex'),'00112233-4455-6677-8899-aabbccddeeff','中文🙂é  ',true,
 ' {"d":1,"d":9007199254740993.000,"b":1e3} ',' {"d":1,"d":9007199254740993.000,"b":1e3} '),
(2,-0.000000000000000000000001,0,-0.000999, 0.000, '294276-12-31 23:59:59.999999',
 '2000-01-01 00:00:00-04:30','00:00:00.000001',decode('','hex'),NULL,'',false,'null','null'),
(3,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL);
ALTER TABLE src.types26 ADD COLUMN huge numeric(1000,-1000);
UPDATE src.types26 SET n=('-'||repeat('9',131072)||'.'||repeat('1',16383))::numeric,
 huge=(repeat('8',1000)||repeat('0',1000))::numeric WHERE id=2;
CREATE TABLE src.root26(id int PRIMARY KEY, txt text) PARTITION BY RANGE(id);
CREATE TABLE src.mid26 PARTITION OF src.root26 FOR VALUES FROM (0) TO (100) PARTITION BY LIST(id);
CREATE TABLE src.a26 PARTITION OF src.mid26 FOR VALUES IN (1,2);
CREATE TABLE src.b26 PARTITION OF src.mid26 DEFAULT;
INSERT INTO src.root26 VALUES (1,'a'),(2,''),(3,NULL);
CREATE TABLE src.left26(a int, label varchar);
CREATE TABLE src.right26(b int);
CREATE TABLE src.both26(txt text) INHERITS(src.left26,src.right26);
INSERT INTO src.left26 VALUES(7,'');
INSERT INTO src.right26 VALUES(8);
INSERT INTO src.both26 VALUES(7,'',8,'double'),(7,'',8,'double'),(9,NULL,10,NULL);
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;`)
	d := testkit.StartSQLTarget(t, "kingbasees")
	m := pgMigration(t, db, testkit.BuildTagged(t, "dbark", "kingbasees"), "dbark_probe", d.URL(), d.CAFile)
	t.Run("offline", func(t *testing.T) {
		offline := kbFresh(t, db, d, m.bin, "dbark_offline_26")
		offline.pgApproveChanges(t, 10)
		var h capture.Header
		if json.Unmarshal([]byte(offline.cli(t, 0, offline.exportArgs("bundle")...)), &h) != nil || h.PlanHash != offline.plan.PlanHash || len(h.CaptureHash) != 64 {
			t.Fatal("package header")
		}
		offline.env[0] = "SRC8="
		if err := os.Remove(offline.file("freeze.json")); err != nil {
			t.Fatal(err)
		}
		offline.cli(t, 0, "apply", "--package", "bundle", "--expected-plan-hash", h.PlanHash, "--expected-capture-hash", h.CaptureHash, "--run-dir", "run", "--yes")
		offline.cli(t, 0, "verify", "--package", "bundle", "--run-dir", "run", "--level", "full")
		if status := offline.kbStatus(t); !status.ReadyForCutover || status.Target.LoadedRows != 16 {
			t.Fatal("offline proof")
		}
	})
	m.pgApproveChanges(t, 10)
	sealed := m.capture(t, "capture.json", 0)
	want := map[string]int64{`sale"25`: 5, "empty25": 0, "types26": 3, "root26": 0, "mid26": 0, "a26": 2, "b26": 1, "left26": 1, "right26": 1, "both26": 3}
	if len(sealed.Tables) != len(want) || sealed.Archive == nil || sealed.Encoding != "postgresql_structure_v3" {
		t.Fatal("incomplete table spool")
	}
	for i, o := range m.plan.Tables() {
		n, ok := want[o.Name]
		if !ok || sealed.Tables[i].Rows != n || o.Spool != (len(o.PrimaryKey) == 0) {
			t.Fatal("wrong coverage", o.Name, sealed.Tables[i].Rows)
		}
	}
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 0, "verify", "--level", "full", "--run-dir", "run")
	var r verify.Report
	if err := json.Unmarshal([]byte(readFile(t, m.file("run/verify.json"))), &r); err != nil || r.Encoding != value.PostgresVersion || !r.ReadyForCutover || r.Conclusion != "passed_with_approved_changes" || len(r.StructureChanges) != 10 || r.Coverage.Matched != len(want) {
		t.Fatal("full report", err, r.Status, r.Conclusion, r.Coverage, len(r.StructureChanges))
	}
	got := kbSQL(t, d, `SET TIME ZONE 'UTC';
SELECT count(*) FROM dbark_probe.types26 WHERE id=1
 AND wide::text='123456789012345678901234567890123456789.123456789012345678901200'
 AND rounded=-1234500 AND tiny=0.000123 AND n='NaN'::numeric
 AND local_ts=timestamp '0001-01-01 00:00:00.001 BC' AND instant=timestamptz '2024-02-29 23:59:59.000001+00'
 AND clock_time=time '24:00:00' AND bin=decode('0001ff00','hex') AND guid='00112233-4455-6677-8899-aabbccddeeff'
 AND txt='中文🙂é  ' AND flag AND j::text=' {"d":1,"d":9007199254740993.000,"b":1e3} '
 AND jb::text='{"b": 1000, "d": 9007199254740993.000}';
SELECT count(*) FROM dbark_probe.types26 WHERE id=2 AND wide=-0.000000000000000000000001 AND tiny=-0.000999
 AND n::text=('-'||repeat('9',131072)||'.'||repeat('1',16383))
 AND huge::text=(repeat('8',1000)||repeat('0',1000))
 AND local_ts=timestamp '294276-12-31 23:59:59.999999' AND instant=timestamptz '2000-01-01 04:30:00+00'
 AND clock_time=time '00:00:00.000001' AND octet_length(bin)=0 AND txt='' AND NOT flag AND j::text='null' AND jb::text='null';
SELECT count(*) FROM dbark_probe.types26 WHERE id=3 AND bin IS NULL AND txt IS NULL AND j IS NULL AND jb IS NULL AND flag IS NULL;
SELECT (SELECT count(*) FROM dbark_probe.root26),(SELECT count(*) FROM dbark_probe.mid26),
 (SELECT sum(id) FROM dbark_probe.a26),(SELECT sum(id) FROM dbark_probe.b26),
 (SELECT sum(a) FROM dbark_probe.left26),(SELECT sum(b) FROM dbark_probe.right26),
 (SELECT count(*) FROM dbark_probe.both26 WHERE a=7 AND b=8 AND txt='double');`)
	if got != "1\n1\n1\n0|0|3|3|7|8|2" {
		t.Fatal("native golden values", got)
	}
	kbSQL(t, d, `UPDATE dbark_probe.types26 SET bin=NULL WHERE id=2;`)
	m.cli(t, 6, "verify", "--level", "full", "--run-dir", "run")
}

// Resume a committed control schema published by an earlier executable.
func TestPostgresKingbasePriorRun(t *testing.T) {
	t.Run("v10", func(t *testing.T) { testKingbasePrior(t, "DBARK_PG_BASIC_ROOT", 10, "postgresql_basic_v1") })
	t.Run("v11", func(t *testing.T) { testKingbasePrior(t, "DBARK_PG_TYPED_ROOT", 11, "postgresql_types_v2") })
}

func testKingbasePrior(t *testing.T, env string, version int, encoding string) {
	prev := os.Getenv(env)
	if prev == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_KINGBASEES_INTEGRATION") != "1" {
		t.Skip("set " + env + " to the prior KingbaseES fault build")
	}
	root, err := filepath.Abs(prev)
	if err != nil {
		t.Fatal(err)
	}
	db := pgSource25(t)
	d := testkit.StartSQLTarget(t, "kingbasees")
	m := pgMigration(t, db, testkit.Binary(filepath.Join(root, "bin/dbark")), "dbark_probe", d.URL(), d.CAFile)
	current, err := filepath.Abs("../../evidence/targets/kingbasees/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	m.yaml = strings.Replace(m.yaml, current, filepath.Join(root, "evidence/targets/kingbasees/profile.json"), 1)
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.pgApprove(t)
	if m.plan.FormatVersion != version || m.capture(t, "capture.json", 0).Encoding != encoding {
		t.Fatal("expected old approval")
	}
	result := m.bin.RunIn(t, m.dir, append(m.env, "DBARK_TEST_POINT=after_ddl"), m.applyArgs("run")...)
	m.safe(t, result.Stderr+result.Stdout)
	if result.Code != 99 || !strings.Contains(result.Stderr, "DBARK_PAUSED after_ddl") {
		t.Fatal("old executable did not stop after DDL")
	}
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.bin = testkit.BuildTagged(t, "dbark", "kingbasees")
	if s := m.kbStatus(t); s.Status != "PREPARING" {
		t.Fatal("prior binding not recognized", s.Status)
	}
	m.cli(t, 0, "resume", "--run-dir", "run")
	m.kbReady(t)
}
