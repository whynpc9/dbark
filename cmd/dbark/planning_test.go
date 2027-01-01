package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInspectPlanSQLServer(t *testing.T) {
	db := testkit.StartDatabase(t, "sqlserver")
	bin := testkit.Build(t, "dbark")
	db.SQL(t, `CREATE DATABASE dbark_test
GO
CREATE LOGIN reader7 WITH PASSWORD='`+db.Password+`'
GO
USE dbark_test
CREATE USER reader7 FOR LOGIN reader7
GRANT VIEW DEFINITION TO reader7
GRANT SELECT ON sys.sql_expression_dependencies TO reader7
GRANT SELECT ON SCHEMA::dbo TO reader7
CREATE TABLE dbo.[order"line]]s] (
    [select] nvarchar(20) NULL, [a]]b] bigint NOT NULL PRIMARY KEY,
    [x.y] char(3) NOT NULL, amount decimal(38,8), code tinyint, label nchar(8), tag varchar(40))
CREATE TABLE dbo.empty_table (id int PRIMARY KEY)
INSERT dbo.[order"line]]s] VALUES(N'ROW_NEVER_LOG', 987654321098765432, 'A', 123.45, 255,N'z','data')
GO
CREATE SCHEMA other
GO
GRANT SELECT ON SCHEMA::other TO reader7
CREATE TABLE other.outside_scope (id uniqueidentifier PRIMARY KEY)
GO
CREATE TYPE other.tvp AS TABLE (k int)
GO
CREATE XML SCHEMA COLLECTION other.xs AS
N'<xs:schema xmlns:xs="http://www.w3.org/2001/XMLSchema"><xs:element name="NEVER_COPY_XSD" type="xs:int"/></xs:schema>'`)
	dir := t.TempDir()
	path := filepath.Join(dir, "migration.yaml")
	dsn := strings.Replace(db.DSN("reader7", db.Password), "database=master", "database=dbark_test", 1)
	writeFile(t, filepath.Join(dir, "ca.pem"), []byte(readFile(t, db.CAFile)))
	profileRoot, err := filepath.Abs("../../evidence/dm8")
	if err != nil {
		t.Fatal(err)
	}
	var approvals string
	config := func(schema, profile string) {
		t.Helper()
		y := `format_version: 1
source: {kind: sqlserver, dsn_env: SRC7, schemas: [` + schema + `], ca_file: ca.pem}
target: {kind: dm8, dsn_env: DEST7, namespace: DBARK_PROBE, schema_mappings: [{source: dbo}], profile_file: '` + profile + `'}
`
		writeFile(t, path, []byte(y+approvals))
	}
	safe := func(data string) {
		t.Helper()
		for _, secret := range []string{"sqlserver://", db.Password, "ROW_NEVER_LOG", "987654321098765432", "NEVER_COPY_DEFAULT", "NEVER_COPY_VIEW", "NEVER_COPY_XSD", "DEST7", "SRC7"} {
			if strings.Contains(data, secret) {
				t.Fatal("secret or business value in CLI output")
			}
		}
	}
	run := func(code int, args ...string) string {
		t.Helper()
		env := []string{"SRC7=", "DEST7="}
		if args[0] == "inspect" {
			env[0] = "SRC7=" + dsn
		}
		r := bin.RunEnv(t, env, args...)
		safe(r.Stdout + r.Stderr)
		if r.Code != code || r.Stderr == "" {
			t.Fatalf("%s: expected %d, got %+v", args[0], code, r)
		}
		if code == 0 || code == 3 {
			var summary struct {
				Status string
				Ready  *bool `json:"ready_for_cutover"`
			}
			if json.Unmarshal([]byte(r.Stdout), &summary) != nil || summary.Ready == nil || *summary.Ready || summary.Status == "" {
				t.Fatalf("missing stage status: %s", r.Stdout)
			}
		}
		return r.Stdout
	}
	inspect := func(name string, code int) catalog.Inventory {
		t.Helper()
		file := filepath.Join(dir, name)
		stdout := run(code, "inspect", "--config", path, "--out", file)
		data := readFile(t, file)
		safe(data)
		var inv catalog.Inventory
		if json.Unmarshal([]byte(data), &inv) != nil || len(inv.InventoryHash) != 64 || !strings.Contains(stdout, inv.InventoryHash) ||
			inv.Complete != (code == 0) || inv.ReadyForCutover {
			t.Fatal("invalid inventory")
		}
		return inv
	}
	makePlan := func(name, input string, code int) (plan.Plan, string) {
		t.Helper()
		out := filepath.Join(dir, name)
		stdout := run(code, "plan", "--config", path, "--inventory", filepath.Join(dir, input), "--out", out)
		file := filepath.Join(out, "plan.json")
		data := readFile(t, file)
		sql := readFile(t, filepath.Join(out, "ddl.sql"))
		safe(data + sql)
		var summary struct {
			Hash       string `json:"plan_hash"`
			Executable bool
		}
		if json.Unmarshal([]byte(stdout), &summary) != nil || len(summary.Hash) != 64 || summary.Executable != (code == 0) {
			t.Fatal("bad plan summary")
		}
		p, err := plan.Read(file, summary.Hash)
		if err != nil || p.Executable != summary.Executable || p.ReadyForCutover {
			t.Fatalf("invalid plan: %v", err)
		}
		return p, sql
	}
	gateway := filepath.Join(profileRoot, "gateway/profile.json")
	config("dbo", gateway)
	inv := inspect("inv", 0)
	if len(inv.Objects) != 2 || len(inv.Gaps) != 0 || inv.Source.Database != "dbark_test" {
		t.Fatalf("unexpected scope or permission gaps: %+v", inv.Gaps)
	}
	for _, o := range inv.Objects {
		if o.Kind != "table" || len(o.StableID) != 64 || len(o.Fingerprint) != 64 {
			t.Fatal("missing catalog identity")
		}
		if o.Name == "empty_table" {
			continue
		}
		if o.QualifiedName != `[dbo].[order"line]]s]` || !slices.Equal(o.PrimaryKey, []string{"a]b"}) || len(o.Columns) != 7 ||
			o.Columns[0].Type != "nvarchar" || o.Columns[0].MaxBytes != 40 || !o.Columns[0].Nullable || o.Columns[1].Nullable ||
			o.Columns[3].Precision != 38 || o.Columns[3].Scale != 8 {
			t.Fatalf("incorrect table metadata: %+v", o)
		}
	}
	run(7, "inspect", "--config", path, "--out", filepath.Join(dir, "inv"))
	review, _ := makePlan("review", "inv", 3)
	approvals = approveFixtureTypes(t, review)
	config("dbo", gateway)
	p, ddl := makePlan("first", "inv", 0)
	if len(p.Objects) != 2 || len(p.Target.ProfileID) != 64 || p.InventoryHash != inv.InventoryHash ||
		p.Objects[0].Decision != "auto" || p.Objects[1].Decision != "auto" || p.Objects[0].StableID >= p.Objects[1].StableID ||
		!strings.Contains(ddl, `CREATE TABLE "DBARK_PROBE"."order""line]s" (
    "select" VARCHAR(20 CHAR),
    "a]b" BIGINT NOT NULL,
    "x.y" CHAR(3 CHAR) NOT NULL,
    "amount" DECIMAL(38,8),
    "code" SMALLINT CHECK ("code" BETWEEN 0 AND 255),
    "label" CHAR(8 CHAR),
    "tag" VARCHAR(40 CHAR),
    PRIMARY KEY ("a]b")
);`) || strings.Count(ddl, "CREATE TABLE") != 2 {
		t.Fatalf("unexpected DDL: %s", ddl)
	}
	run(7, "plan", "--config", path, "--inventory", filepath.Join(dir, "inv"), "--out", filepath.Join(dir, "first"))
	if again := inspect("again", 0); again.InventoryHash != inv.InventoryHash {
		t.Fatal("inventory depends on time")
	}
	slices.Reverse(inv.Objects)
	for _, o := range inv.Objects {
		slices.Reverse(o.Columns)
	}
	inv.CreatedAt = inv.CreatedAt.AddDate(1, 0, 0)
	inv.DisplayOrder = []string{inv.Objects[0].StableID, inv.Objects[1].StableID}
	compact, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "reordered"), compact)
	q, sql := makePlan("repeat", "reordered", 0)
	if q.PlanHash != p.PlanHash || ddl != sql {
		t.Fatal("non-deterministic approval")
	}
	for _, replacement := range [][2]string{
		{`"format_version":5`, `"format_version":5,"format_version":5`},
		{`"precision":38`, `"precision":38,"override":true`},
		{`"scale":8`, `"scale":8.0`},
		{`"type":"int"`, `"type":"bigint"`},
	} {
		bad := strings.Replace(string(compact), replacement[0], replacement[1], 1)
		writeFile(t, filepath.Join(dir, "bad"), []byte(bad))
		run(7, "plan", "--config", path, "--inventory", filepath.Join(dir, "bad"), "--out", filepath.Join(dir, "rejected"))
		if _, err := os.Stat(filepath.Join(dir, "rejected")); !os.IsNotExist(err) {
			t.Fatal("published a plan from an unsafe inventory")
		}
	}
	config("dbo", filepath.Join(profileRoot, "direct/profile.json"))
	unverified, _ := makePlan("no-tls", "inv", 3)
	if !slices.Contains(unverified.Target.Missing, "tls_verify") || unverified.Objects[0].Decision != "unverified" {
		t.Fatal("trusted direct route")
	}
	config("dbo", "absent.json")
	missing, _ := makePlan("missing", "inv", 3)
	if missing.Objects[0].Decision != "unverified" {
		t.Fatal("trusted missing profile")
	}
	config("other", gateway)
	run(7, "plan", "--config", path, "--inventory", filepath.Join(dir, "inv"), "--out", filepath.Join(dir, "wrong-scope"))

	config("", gateway)
	if all := inspect("all-schemas", 0); len(all.Objects) != 5 {
		t.Fatalf("expected three user tables, one table type and one XML collection, got %d objects", len(all.Objects))
	}
	config("dbo", gateway)
	// Each schema object must block an otherwise executable plan on its own.
	for _, tc := range []struct{ name, kind, create, drop string }{
		{"tvp", "table_type", "CREATE TYPE dbo.tvp AS TABLE (k int NOT NULL PRIMARY KEY)", "DROP TYPE dbo.tvp"},
		{"xs", "xml_schema_collection", `CREATE XML SCHEMA COLLECTION dbo.xs AS
N'<xs:schema xmlns:xs="http://www.w3.org/2001/XMLSchema"><xs:element name="NEVER_COPY_XSD" type="xs:string"/></xs:schema>'`, "DROP XML SCHEMA COLLECTION dbo.xs"},
	} {
		db.SQL(t, "USE dbark_test\nGO\n"+tc.create)
		snapshot := inspect(tc.name, 0)
		if tc.kind == "xml_schema_collection" {
			db.SQL(t, "USE dbark_test\nDENY VIEW DEFINITION ON XML SCHEMA COLLECTION::dbo.xs TO reader7")
			denied := inspect("hidden-xml", 3)
			if !slices.Contains(denied.Gaps, catalog.Gap{Scope: "dbark_test", Reason: "definition_denied"}) {
				t.Fatal("missing XML collection definition denial")
			}
		}
		db.SQL(t, "USE dbark_test\nGO\n"+tc.drop)
		if len(snapshot.Objects) != len(inv.Objects)+1 {
			t.Errorf("expected one additional %s in inventory, got %d total objects", tc.kind, len(snapshot.Objects))
			continue
		}
		report, script := makePlan(tc.name+"-plan", tc.name, 3)
		found := false
		for _, o := range report.Objects {
			if o.Kind == tc.kind && o.QualifiedName == "[dbo].["+tc.name+"]" && o.Decision == plan.Blocked && slices.Contains(o.Reasons, "unsupported_object") {
				found = true
			}
		}
		if !found || script != ddl || report.PlanHash == p.PlanHash {
			t.Errorf("expected a blocking decision without extra DDL for %s", tc.kind)
		}
	}
	db.SQL(t, `USE dbark_test
CREATE TABLE dbo.no_key (id int)
CREATE TABLE dbo.bad_type (id int PRIMARY KEY, bad_1 xml, bad_2 nvarchar(max))
CREATE TABLE dbo.wide_char (id int PRIMARY KEY, payload char(8000) NOT NULL)
CREATE TABLE dbo.wide_binary (id int PRIMARY KEY, payload binary(7900) NULL)
CREATE TABLE dbo.special (id int IDENTITY PRIMARY KEY)
CREATE TABLE dbo.with_default (id int PRIMARY KEY, tag varchar(40) DEFAULT 'NEVER_COPY_DEFAULT')
CREATE INDEX ix_tag ON dbo.with_default(tag)
CREATE TABLE dbo.composite (a int, b int, PRIMARY KEY (b,a))
CREATE SEQUENCE dbo.seq AS int
GO
CREATE VIEW dbo.projection AS SELECT 'NEVER_COPY_VIEW' AS label`)
	unsupported := inspect("unsupported", 0)
	blocked, sql := makePlan("blocked", "unsupported", 3)
	decisions := map[string]bool{}
	changes := map[string]string{"special": "reseed_identity", "seq": "disable_cache"}
	for _, o := range blocked.Objects {
		if action, ok := changes[o.Name]; ok && o.Decision == plan.OverrideRequired &&
			slices.Contains(o.Reasons, "structure_approval_required") && len(o.Changes) == 1 &&
			o.Changes[0].Action == action && !o.Changes[0].Approved {
			delete(changes, o.Name)
		}
		if o.Decision == "blocked" && len(o.Reasons) > 0 {
			decisions[o.Name] = true
		}
		if o.Name == "composite" && !slices.Equal(o.PrimaryKey, []string{"b", "a"}) {
			t.Fatal("lost key order")
		}
	}
	if len(changes) != 0 {
		t.Errorf("missing generator approval requests %v", changes)
	}
	for _, name := range []string{"bad_type", "wide_char", "wide_binary", "with_default", "ix_tag", "projection", "composite"} {
		if !decisions[name] {
			t.Errorf("missing blocking decision for %s", name)
		}
	}
	for _, o := range blocked.Tables() {
		if o.Name != "no_key" {
			continue
		}
		extra, err := blocked.CreateTable(o)
		if err != nil || !o.Spool || !strings.Contains(sql, extra) {
			t.Fatal("missing spool DDL", err)
		}
		sql = strings.Replace(sql, extra, "", 1)
	}
	if len(blocked.Objects) != len(unsupported.Objects) || !strings.Contains(sql, strings.TrimSpace(ddl)) {
		t.Fatal("ignored object or partial DDL")
	}
	db.SQL(t, `USE dbark_test
GO
CREATE FUNCTION dbo.filter7(@id int) RETURNS TABLE WITH SCHEMABINDING AS RETURN SELECT 1 AS allowed WHERE @id>0
GO
CREATE SECURITY POLICY dbo.policy7 ADD FILTER PREDICATE dbo.filter7(id) ON dbo.no_key WITH (STATE=ON)
DENY SELECT ON OBJECT::dbo.empty_table TO reader7
DENY VIEW DEFINITION ON OBJECT::dbo.empty_table TO reader7
DENY SELECT ON OBJECT::dbo.[order"line]]s] (amount) TO reader7`)
	gaps := inspect("denied", 3)
	if !slices.Contains(gaps.Gaps, catalog.Gap{Scope: "[dbo].[no_key]", Reason: "row_security"}) ||
		!slices.Contains(gaps.Gaps, catalog.Gap{Scope: "dbark_test", Reason: "definition_denied"}) ||
		!slices.Contains(gaps.Gaps, catalog.Gap{Scope: `[dbo].[order"line]]s].[amount]`, Reason: "select"}) {
		t.Fatalf("missed hidden object or denied column: %+v", gaps.Gaps)
	}
	incomplete, _ := makePlan("incomplete", "denied", 3)
	if incomplete.InventoryComplete || len(incomplete.Gaps) == 0 {
		t.Fatal("incomplete discovery lost")
	}
	config("missing_schema", gateway)
	if v := inspect("not-visible", 3); len(v.Objects) != 0 || len(v.Gaps) == 0 {
		t.Fatal("missing schema silently accepted")
	}
	t.Run("migrate preserves incomplete inspection on first run and retry", func(t *testing.T) {
		work := filepath.Join(dir, "work")
		migrate := func(src, status string) {
			t.Helper()
			r := bin.RunEnv(t, []string{"SRC7=" + src, "DEST7="}, "migrate", "--config", path, "--work-dir", work, "--yes")
			safe(r.Stdout + r.Stderr)
			var result struct {
				Stage, Status string
				Ready         *bool `json:"ready_for_cutover"`
			}
			if r.Code != 3 || json.Unmarshal([]byte(r.Stdout), &result) != nil || result.Stage != "inspect" ||
				result.Status != status || result.Ready == nil || *result.Ready {
				t.Fatalf("expected inspection status %s, got %+v", status, r)
			}
		}
		file := filepath.Join(work, "inventory.json")
		migrate(strings.Replace(dsn, "database=dbark_test", "database=absent", 1), "FAILED")
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatal("failed connection published an inventory")
		}
		migrate(dsn, "incomplete")
		inv, err := catalog.Read(file)
		if err != nil || inv.Complete || inv.Status != "incomplete" {
			t.Fatal("missing incomplete inventory", err)
		}
		migrate("", inv.Status) // Reuse the artifact without source credentials.
		if _, err := os.Stat(filepath.Join(work, "plan")); !os.IsNotExist(err) {
			t.Fatal("migrate advanced beyond incomplete inspection")
		}
	})
}
