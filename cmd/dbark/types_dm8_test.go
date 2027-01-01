//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/value"
)

// Use an independently built v1 CLI, including its own target profile.
// The current CLI must not silently re-plan or upgrade an existing run.
func TestTypesSQLServerDM8Legacy(t *testing.T) {
	root := os.Getenv("DBARK_V1_ROOT")
	if root == "" || os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("set DBARK_V1_ROOT to the extracted v1 build")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	current := testkit.BuildTagged(t, "dbark", "dm8")
	m := prepare(t, current, dsn, ca)
	oldProfile := filepath.Join(root, "evidence/dm8/gateway/profile.json")
	yaml, _, _ := strings.Cut(m.yaml, "policy: {type_approvals:")
	yaml = strings.Replace(yaml, dboMapping, "", 1)
	path, err := filepath.Abs("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	yaml = strings.Replace(yaml, path, oldProfile, 1)
	yaml = strings.Replace(yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	writeFile(t, m.file("migration.yaml"), []byte(yaml))
	m.bin = testkit.Binary(filepath.Join(root, "bin/dbark"))
	m.cli(t, 0, "inspect", "--out", "v1-inv.json", "--config", "migration.yaml")
	m.cli(t, 0, "plan", "--config", "migration.yaml", "--inventory", "v1-inv.json", "--out", "plan")
	var old plan.Plan
	if json.Unmarshal([]byte(readFile(t, m.file("plan/plan.json"))), &old) != nil || old.Rules != plan.LegacyRules || old.FormatVersion != 1 {
		t.Fatal("expected v1 plan")
	}
	m.plan, err = plan.Read(m.file("plan/plan.json"), old.PlanHash)
	if err != nil {
		t.Fatal(err)
	}
	out := m.cli(t, 0, "capture", "--plan", "plan/plan.json", "--expected-plan-hash", old.PlanHash, "--freeze-evidence", "freeze.json", "--out", "capture.json")
	var header capture.Header
	if json.Unmarshal([]byte(out), &header) != nil || len(header.CaptureHash) != 64 {
		t.Fatal("missing v1 capture")
	}
	m.hash = header.CaptureHash
	args := m.applyArgs("run")
	args[2] = "plan/plan.json"
	m.cli(t, 0, args...)
	before := m.verify(t, 0)
	m.bin = current
	m.cli(t, 0, "status", "--run-dir", "run", "--format", "json")
	after := m.verify(t, 0)
	if after.Encoding != value.LegacyVersion || after.Mapping != plan.LegacyRules ||
		after.IdentityHash != before.IdentityHash || len(after.Tables) != 2 || len(before.Tables) != 2 {
		t.Fatal("v1 identity changed")
	}
	for i, table := range m.details(t, "run").Tables {
		if table.SchemaHash != before.Tables[i].SchemaHash || *table.Source != *before.Tables[i].Source || *table.Target != *before.Tables[i].Target {
			t.Fatal("v1 evidence changed")
		}
	}
}

// F01–F03 use both native SQL clients in addition to the CLI's independent
// readers. A shared representation error must not make a round trip pass.
func TestTypesSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-types")
	}
	dest := testkit.StartDM8(t)
	dsn, ca := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	m.db.SQL(t, `USE dbark8
CREATE TABLE dbo.core11 (
	id int NOT NULL PRIMARY KEY, flag bit, cash money, petty smallmoney, units numeric(38,0), fraction decimal(38,38),
	single_fp real, double_fp float(53), d date, tm time(7), seconds_only time(0),
	wall datetime2(7), z datetimeoffset(7), old_dt datetime, minute_dt smalldatetime,
	guid uniqueidentifier, fixed_bin binary(4), bytes_val varbinary(8000), label nvarchar(32), rv rowversion)
INSERT dbo.core11 (id,flag,cash,petty,units,fraction,single_fp,double_fp,d,tm,seconds_only,wall,z,old_dt,minute_dt,guid,fixed_bin,bytes_val,label)
VALUES (1,1,-922337203685477.5808,-214748.3648,-99999999999999999999999999999999999999,
	CAST('0.00000000000000000000000000000000000001' AS decimal(38,38)),3.4028234663852886E38,
	1.7976931348623157E308,'0001-01-01','23:59:59.1234560','10:20:30',
	'0001-01-01T00:00:00.0000001','2024-02-29T23:59:59.1234567-00:30',
	'1753-01-01T00:00:00.003','2079-06-06T23:59:00','00112233-4455-6677-8899-aabbccddeeff',0x00FF,0x,N'中文🧪é  ')
INSERT dbo.core11 (id,flag,cash,petty,units,fraction,single_fp,double_fp,d,tm,seconds_only,wall,z,old_dt,minute_dt,guid,fixed_bin,bytes_val,label)
VALUES (2,0,922337203685477.5807,214748.3647,99999999999999999999999999999999999999,
	CAST('-0.99999999999999999999999999999999999999' AS decimal(38,38)),-1.23456,-2.2250738585072014E-308,
	'9999-12-31','00:00:00','00:00:00','9999-12-31T23:59:59.9999999','9999-12-31T23:59:59.9999999+14:00',
	'9999-12-31T23:59:59.997','1900-01-01T00:00:00','ffffffff-ffff-ffff-ffff-ffffffffffff',0x00000000,0x00FF0100,N'')
INSERT dbo.core11 (id) VALUES (3)`)
	rv := m.db.SQL(t, "SELECT CONVERT(varchar(16),CONVERT(binary(8),rv),2) FROM dbark8.dbo.core11 WHERE id=1")
	if len(rv) != 16 || strings.Trim(rv, "0123456789ABCDEF") != "" {
		t.Fatalf("source rowversion fixture length %d", len(rv))
	}
	// V06. These checks bypass both Go decoders and the canonical encoder.
	if got := m.db.SQL(t, `SELECT COUNT_BIG(*) FROM dbark8.dbo.core11
WHERE (id=1 AND CONVERT(varchar(64),fraction)='0.00000000000000000000000000000000000001'
 AND LOWER(CONVERT(char(36),guid))='00112233-4455-6677-8899-aabbccddeeff'
 AND DATEPART(TZOFFSET,z)=-30 AND DATALENGTH(bytes_val)=0)
 OR (id=2 AND label IS NOT NULL AND DATALENGTH(label)=0)
 OR (id=3 AND bytes_val IS NULL AND label IS NULL AND z IS NULL)`); got != "3" {
		t.Fatal("native source golden values changed")
	}
	m.dir = t.TempDir()
	m.yaml = strings.Replace(m.yaml, "security: {", "security: {spool_dir: scratch, ", 1)
	m.approve(t)
	index := -1
	for i, o := range m.plan.Objects {
		if o.Name == "core11" {
			index = i
		}
	}
	if index < 0 {
		t.Fatal("missing type fixture")
	}
	o := m.plan.Objects[index]
	if o.Decision != plan.Auto || !o.BehaviorChanged || len(o.TypeApprovalHash) != 64 || len(o.Mappings) != 20 ||
		!o.Mappings[9].Narrowing || !o.Mappings[12].Narrowing || !o.Mappings[17].Narrowing || o.Mappings[19].Canonical.Kind != "rowversion" {
		t.Fatal("missing approval or narrowing")
	}
	for _, test := range []struct{ column, literal string }{
		{"tm", "01:02:03.1234567"}, {"d", "1582-10-10"}, {"wall", "1582-10-05T00:00:00"},
		{"z", "2024-02-29T12:00:00-13:00"}, {"z", "1582-10-14T12:00:00+05:45"},
	} {
		m.db.SQL(t, "USE dbark8\nINSERT dbo.core11(id,"+test.column+") VALUES(4,'"+test.literal+"')")
		m.capture(t, "blocked.json", 3)
		if _, err := os.Stat(m.file("blocked.json")); !os.IsNotExist(err) {
			t.Fatal("published an inexact capture")
		}
		m.db.SQL(t, "USE dbark8\nDELETE dbo.core11 WHERE id=4")
	}
	m.db.SQL(t, `USE dbark8
INSERT dbo.core11(id,bytes_val) VALUES (4,CONVERT(varbinary(8000),REPLICATE('Z',7900)))`)
	m.capture(t, "blocked.json", 3)
	if _, err := os.Stat(m.file("blocked.json")); !os.IsNotExist(err) {
		t.Fatal("published an over-budget row")
	}
	m.db.SQL(t, "USE dbark8\nDELETE dbo.core11 WHERE id=4")
	dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TABLE')`)
	sealed := m.capture(t, "capture.json", 0)
	checks := sealed.Tables[index].Preflight
	if sealed.Encoding != capture.Encoding || len(checks) != 20 || checks[9].Checked != 3 ||
		checks[9].NonNull != 2 || !checks[9].Narrowing || checks[19].NonNull != 3 || checks[19].Decision != "exact" {
		t.Fatal("incomplete value preflight")
	}
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	r := m.verify(t, 0)
	if r.Encoding != value.Version || r.Mapping != plan.Rules || r.Coverage.Matched != 3 ||
		r.Tables[index].TypeApprovalHash != o.TypeApprovalHash || !r.Tables[index].BehaviorChanged ||
		*r.Tables[index].Source != *r.Tables[index].Target || len(r.ApprovedLosses) != 0 {
		t.Fatal("incomplete exact comparison")
	}
	// LENGTHB of an empty value is NULL on the measured build. Bracket
	// it to measure the payload and test IS NOT NULL independently.
	for _, check := range []struct{ name, predicate string }{
		{"money", `"id"=1 AND "flag"=1 AND "cash"=-922337203685477.5808 AND "petty"=-214748.3648`},
		{"decimal", `"id"=1 AND CAST("fraction" AS VARCHAR(64))='0.00000000000000000000000000000000000001'
			AND CAST("units" AS VARCHAR(64))='-99999999999999999999999999999999999999'`},
		{"calendar", `"id"=1 AND TO_CHAR("d",'YYYY-MM-DD')='0001-01-01' AND TO_CHAR("tm",'HH24:MI:SS.FF6')='23:59:59.123456'
			AND TO_CHAR("wall",'YYYY-MM-DD HH24:MI:SS.FF7')='0001-01-01 00:00:00.0000001'`},
		{"offset", `"id"=1 AND TO_CHAR("z",'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM')='2024-02-29 23:59:59.1234567 -00:30'`},
		{"uuid", `"id"=1 AND RAWTOHEX("guid")='00112233445566778899AABBCCDDEEFF'`},
		{"rowversion", `"id"=1 AND RAWTOHEX("rv")='` + rv + `'`},
		{"fixed binary", `"id"=1 AND RAWTOHEX("fixed_bin")='00FF0000'`},
		{"empty binary", `"id"=1 AND "bytes_val" IS NOT NULL AND LENGTH('A'||RAWTOHEX("bytes_val")||'A')=2`},
		{"unicode", `"id"=1 AND LENGTHB("label")=15`},
		{"empty string", `"id"=2 AND "flag"=0 AND RAWTOHEX("bytes_val")='00FF0100' AND "label" IS NOT NULL AND LENGTHB('A'||"label"||'A')=2`},
		{"null", `"id"=3 AND "bytes_val" IS NULL AND "label" IS NULL AND "wall" IS NULL AND "z" IS NULL AND "flag" IS NULL`},
	} {
		t.Run(check.name, func(t *testing.T) {
			dest.AssertSQL(t, `EXISTS (SELECT 1 FROM DBARK_PROBE."core11" WHERE `+check.predicate+")")
		})
	}
	// The new representation is the same instant with a different offset.
	dest.Admin(t, `UPDATE DBARK_PROBE."core11" SET "z"=TO_TIMESTAMP_TZ('2024-03-01 00:29:59.1234567 +00:00',
		'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM') WHERE "id"=1;
COMMIT;`)
	checkColumn := func(ordinal int) {
		t.Helper()
		got := m.verify(t, 6).Tables[index]
		if len(got.Differences) == 0 {
			t.Fatal("lost original value")
		}
		for _, bucket := range got.Differences {
			if len(bucket.Rows) != 1 || !slices.Equal(bucket.Rows[0].Columns, []int{ordinal}) {
				t.Fatal("incorrect changed column", ordinal)
			}
		}
	}
	checkColumn(13)
	dest.Admin(t, `UPDATE DBARK_PROBE."core11" SET "z"=TO_TIMESTAMP_TZ('2024-02-29 23:59:59.1234567 -00:30',
		'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM'),"rv"=HEXTORAW('0000000000000000') WHERE "id"=1;
COMMIT;`)
	checkColumn(20)
}
