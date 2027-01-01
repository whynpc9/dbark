package main_test

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

func pgSource25(t *testing.T) testkit.Database {
	t.Helper()
	db := testkit.StartDatabase(t, "postgresql")
	db.SQL(t, `CREATE ROLE reader25 LOGIN PASSWORD '`+db.Password+`';
GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO reader25;
CREATE SCHEMA src;
CREATE TABLE src."sale""25" (label varchar(40), id bigint PRIMARY KEY, qty int NOT NULL, rank25 smallint, amount numeric(38,8), active boolean);
CREATE TABLE src.empty25(id smallint PRIMARY KEY);
INSERT INTO src."sale""25" VALUES
('中文🧪é  ',-9223372036854775808,-2147483648,-32768,-123456789012345678901234567890.12345678,true),
('',-1,0,0,0.00000001,false),(NULL,0,1,NULL,NULL,NULL),
('NEVER_LOG',9007199254740993,2,-2,123.00000001,true),
('last',9223372036854775807,2147483647,32767,999999999999999999999999999999.99999999,false);
GRANT USAGE ON SCHEMA src TO reader25;
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;`)
	return db
}

func pgMigration(t *testing.T, db testkit.Database, bin testkit.Binary, ns, dsn, ca string) *migration {
	t.Helper()
	profile, err := filepath.Abs("../../evidence/targets/kingbasees/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	m := &migration{db: db, dir: t.TempDir(), bin: bin}
	m.yaml = fmt.Sprintf(`format_version: 1
source:
  kind: postgresql
  dsn_env: SRC8
  ca_file: '%s'
  schemas: [src]
  expected_objects:
    - {schema: src, kind: table, name: 'sale"25'}
    - {schema: src, kind: table, name: empty25}
target: {kind: kingbasees, namespace: %s, dsn_env: DST8, ca_file: '%s', profile_file: '%s', schema_mappings: [{source: src}]}
limits: {chunk_target_rows: 2, workers: 1, batch_rows: 1}
verification: {level: full}
security: {encryption_key_env: KEY8, spool_dir: scratch}
`, db.CAFile, ns, ca, profile)
	var key [32]byte
	rand.Read(key[:])
	t.Setenv("KEY8", base64.StdEncoding.EncodeToString(key[:]))
	m.env = []string{"SRC8=" + db.DSN("reader25", db.Password), "DST8=" + dsn}
	m.private = []string{"postgresql://", "kingbase://", "中文🧪", os.Getenv("KEY8")}
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		if pwd, ok := u.User.Password(); ok && pwd != "" {
			m.private = append(m.private, pwd)
		}
	}
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	return m
}

func (m *migration) pgInspect(t *testing.T) catalog.Inventory {
	t.Helper()
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	inv, err := catalog.Read(m.file("inv.json"))
	if err != nil || inv.Source.Kind != "postgresql" || !inv.Complete || len(inv.Objects) != 2 || inv.Discovery == nil || !slices.Equal(inv.Discovery.Database, inv.Discovery.Expected) {
		t.Fatal("inventory", err)
	}
	for _, o := range inv.Objects {
		if !slices.Equal(o.PrimaryKey, []string{"id"}) || o.Kind != "table" || o.Name != "empty25" && (o.QualifiedName != `"src"."sale""25"` || len(o.Columns) != 6 || o.Columns[0].Type != "character varying" || o.Columns[4].Scale != 8) {
			t.Fatal("unexpected PG table", o)
		}
	}
	return inv
}

func (m *migration) pgApprove(t *testing.T) {
	t.Helper()
	inv := m.pgInspect(t)
	out := m.cli(t, 0, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "approved")
	var hdr struct {
		Hash string `json:"plan_hash"`
	}
	if json.Unmarshal([]byte(out), &hdr) != nil {
		t.Fatal("plan header")
	}
	var err error
	m.plan, err = plan.Read(m.file("approved/plan.json"), hdr.Hash)
	if err != nil || !m.plan.Executable || m.plan.Target.Kind != "kingbasees" || len(m.plan.Tables()) != 2 {
		t.Fatal("approval", err)
	}
	m.proof = `{"format_version":1,"level":"frozen_writes","epoch":"NEVER_LOG freeze 25","database":"postgres","server_fingerprint":"` + inv.Source.ServerFingerprint + `","frozen_at":"2026-01-01T00:00:00Z","writes_stopped":true,"transactions_drained":true,"schema_frozen":true}`
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
}

func TestPostgresKingbaseCapture(t *testing.T) {
	m := pgMigration(t, pgSource25(t), testkit.Build(t, "dbark"), "dbark_probe", "", "")
	m.pgApprove(t)
	sealed := m.capture(t, "capture.json", 0)
	tables := m.plan.Tables()
	for i, tbl := range sealed.Tables {
		if tables[i].Name == "empty25" {
			if tbl.Rows != 0 || len(tbl.Chunks) != 1 || tbl.Chunks[0].Rows != 0 {
				t.Fatal("empty table proof")
			}
		} else if tbl.Rows != 5 || len(tbl.Chunks) != 3 || *tbl.Chunks[0].Through != -1 || *tbl.Chunks[1].Through != 9007199254740993 {
			t.Fatal("PG ranges")
		}
	}
	m.db.SQL(t, `ALTER TABLE src.empty25 ADD COLUMN extra integer`)
	m.capture(t, "drift.json", 7)
}

func TestPostgresKingbaseRefusals(t *testing.T) {
	db := pgSource25(t)
	m := pgMigration(t, db, testkit.Build(t, "dbark"), "dbark_probe", "", "")
	m.pgApprove(t)
	// A real numeric NaN is legal in the source declaration but is not
	// representable by the finite decimal comparison contract.
	db.SQL(t, `UPDATE src."sale""25" SET amount='NaN' WHERE id=0;`)
	m.capture(t, "nan.json", 3)
	if _, err := os.Stat(m.file("nan.json")); !os.IsNotExist(err) {
		t.Fatal("sealed nonfinite numeric")
	}
	db.SQL(t, `UPDATE src."sale""25" SET amount=NULL WHERE id=0;
 ALTER TABLE src.empty25 ENABLE ROW LEVEL SECURITY;
 REVOKE SELECT ON src."sale""25" FROM reader25;
 REVOKE EXECUTE ON FUNCTION pg_catalog.pg_control_system() FROM reader25,PUBLIC;`)
	m.cli(t, 3, "inspect", "--config", "migration.yaml", "--out", "incomplete.json")
	inv, err := catalog.Read(m.file("incomplete.json"))
	if err != nil || inv.Complete || inv.Status != "incomplete" {
		t.Fatal("permission gaps", err)
	}
	for _, reason := range []string{"row_level_security", "select", "cluster_identity_not_visible"} {
		if !slices.ContainsFunc(inv.Gaps, func(g catalog.Gap) bool { return g.Reason == reason }) {
			t.Fatal("missing", reason)
		}
	}
	m.cli(t, 3, "plan", "--config", "migration.yaml", "--inventory", "incomplete.json", "--out", "blocked")
	db.SQL(t, `GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO reader25;
 ALTER TABLE src.empty25 DISABLE ROW LEVEL SECURITY;
 CREATE TABLE src.child25(extra int) INHERITS(src.empty25);
 CREATE TABLE src.decl25 (k integer PRIMARY KEY, n numeric(8,-2), g integer GENERATED ALWAYS AS (k+1) STORED, s varchar);
 CREATE UNIQUE INDEX idx25 ON src.decl25(s);
 CREATE VIEW src.view25 AS SELECT * FROM src.empty25;
 CREATE TYPE src.kind25 AS ENUM('one','two');
 CREATE FUNCTION src.fun25(integer) RETURNS integer LANGUAGE SQL AS 'SELECT $1';
 GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;`)
	// Let discovery enumerate the full catalog without a checklist.
	a, b := strings.Index(m.yaml, "  expected_objects:"), strings.Index(m.yaml, "target:")
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml[:a]+m.yaml[b:]))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "features.json")
	inv, err = catalog.Read(m.file("features.json"))
	if err != nil || !inv.Complete {
		t.Fatal("catalog coverage", err)
	}
	for _, kind := range []string{"view", "type", "routine", "index"} {
		if !slices.ContainsFunc(inv.Objects, func(o catalog.Object) bool { return o.Kind == kind }) {
			t.Fatal("missing kind", kind)
		}
	}
	for _, o := range inv.Objects {
		if (o.Name == "empty25" || o.Name == "child25") && !slices.Contains(o.Features, "inheritance") {
			t.Fatal("lost hierarchy")
		}
		if o.Name == "decl25" && (o.Columns[1].Scale != -2 || o.Columns[3].MaxBytes != -1 || !slices.Contains(o.Columns[2].Features, "generated")) {
			t.Fatal("lost typmod or generation")
		}
	}
	m.cli(t, 3, "plan", "--config", "migration.yaml", "--inventory", "features.json", "--out", "unsupported")
	for _, forbidden := range []string{"empty25", "child25", "decl25", "view25", "fun25"} {
		if strings.Contains(readFile(t, m.file("unsupported/ddl.sql")), forbidden) {
			t.Fatal("partial DDL", forbidden)
		}
	}
}
