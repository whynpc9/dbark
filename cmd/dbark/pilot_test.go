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
	"strconv"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

const pilotSeed = 2401
const pilotDir = "testdata/pilot/"

// The same database contains the approved objects and the refusal controls.
// The independent operator checklist includes both schemas on every run.
func pilotSource(t *testing.T, bin testkit.Binary, target, ca string, all bool) (*migration, catalog.Inventory) {
	t.Helper()
	db := testkit.StartDatabase(t, "sqlserver")
	setup := readFile(t, pilotDir+"sqlserver.sql")
	db.SQL(t, strings.ReplaceAll(setup, "{{seed}}", strconv.Itoa(pilotSeed)))
	db.SQL(t, `CREATE LOGIN reader24 WITH PASSWORD='`+db.Password+`'
GO
USE dbark8
CREATE USER reader24 FOR LOGIN reader24
GRANT VIEW DEFINITION TO reader24
GRANT SELECT ON sys.sql_expression_dependencies TO reader24
GRANT SELECT ON SCHEMA::dbo TO reader24
GRANT SELECT ON SCHEMA::rejected TO reader24`)
	if db.SQL(t, readFile(t, pilotDir+"sqlserver-golden.sql")) != "1" {
		t.Fatal("source disagrees with native SQL golden values")
	}
	var want []catalog.Key
	if json.Unmarshal([]byte(readFile(t, pilotDir+"sqlserver-objects.json")), &want) != nil || len(want) != 21 {
		t.Fatal("pilot checklist")
	}
	list, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.Abs("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	schemas := "dbo"
	if all {
		schemas += ", rejected"
	}
	m := &migration{db: db, dir: t.TempDir(), bin: bin}
	m.yaml = fmt.Sprintf(`format_version: 1
source: {kind: sqlserver, dsn_env: SRC8, ca_file: '%s', schemas: [%s], expected_objects: %s}
target: {kind: dm8, dsn_env: DST8, ca_file: '%s', namespace: DBARK_PROBE, schema_mappings: [{source: dbo}], profile_file: '%s'}
limits: {chunk_target_rows: 2, workers: 2, batch_rows: 2}
verification: {level: full, views: result_validated}
security: {encryption_key_env: KEY8, spool_dir: scratch}
`, db.CAFile, schemas, list, ca, dir)
	var raw [32]byte
	rand.Read(raw[:])
	t.Setenv("KEY8", base64.StdEncoding.EncodeToString(raw[:]))
	dsn := strings.Replace(db.DSN("reader24", db.Password), "database=master", "database=dbark8", 1)
	m.env = []string{"SRC8=" + dsn, "DST8=" + target}
	m.private = []string{os.Getenv("KEY8"), string(raw[:]), "中文🧪é", "00FF0100", dsn}
	if target != "" {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal("invalid fixture connection")
		}
		password, ok := u.User.Password()
		if !ok || password == "" {
			t.Fatal("missing fixture password")
		}
		m.private = append(m.private, password)
	}
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.cli(t, 0, "check-config", "--config", "migration.yaml")
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	inv, err := catalog.Read(m.file("inv.json"))
	if err != nil || !inv.Complete || inv.Discovery == nil || !slices.Equal(inv.Discovery.Database, inv.Discovery.Expected) || len(inv.Discovery.Database) != len(want) {
		t.Fatal("incomplete pilot inventory", err)
	}
	return m, inv
}

// Keep the real source and offline planner in public CI even when no
// authorized DM8 server image is available.
func TestPilotSQLServerRefusals(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("run make integration")
	}
	m, inv := pilotSource(t, testkit.Build(t, "dbark"), "", "", true)
	out := m.cli(t, 3, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", "draft")
	var summary struct {
		Hash string `json:"plan_hash"`
	}
	if json.Unmarshal([]byte(out), &summary) != nil {
		t.Fatal("missing draft hash")
	}
	p, err := plan.Read(m.file("draft/plan.json"), summary.Hash)
	if err != nil || p.Executable || len(p.Objects) != 21 || readFile(t, m.file("draft/ddl.sql")) != "" {
		t.Fatal("unsafe draft", err)
	}
	want := map[string][]string{
		"dbo.client24":         {"name_collision"},
		"rejected.client24":    {"name_collision"},
		"rejected.fn24":        {"unsupported_object"},
		"rejected.v_fn24":      {"view_unsafe_dependency"},
		"rejected.composite24": {"nonstandard_primary_key"},
		"rejected.large24":     {"column_2_lob_whole_value_unbounded"},
		"rejected.ix_bad24":    {"filtered_index", "collation_case_accent_or_padding_unverified"},
		"rejected.df_fn24":     nil,
		"rejected.ck_fn24":     nil,
	}
	fn := catalog.Key{Schema: "rejected", Name: "fn24", Kind: "sql_scalar_function"}.ID(inv.Source)
	for _, o := range p.Objects {
		key := o.Schema + "." + o.Name
		reasons, ok := want[key]
		if !ok {
			continue
		}
		delete(want, key)
		if o.Decision != plan.Blocked || len(o.Reasons) == 0 {
			t.Errorf("expected rejection for %s, got %s %v", key, o.Decision, o.Reasons)
		}
		for _, reason := range reasons {
			if !slices.Contains(o.Reasons, reason) {
				t.Errorf("%s missing %s in %v", key, reason, o.Reasons)
			}
		}
		if strings.HasSuffix(o.Name, "_fn24") && !slices.ContainsFunc(o.Dependencies, func(d catalog.Dependency) bool { return d.ObjectID == fn }) {
			t.Errorf("function dependency lost for %s", key)
		}
	}
	if len(want) != 0 {
		t.Fatal("missing negative controls", want)
	}
	m.cli(t, 3, "capture", "--plan", "draft/plan.json", "--expected-plan-hash", summary.Hash, "--freeze-evidence", "freeze.json", "--out", "unsafe.json")
	if _, err := os.Stat(m.file("unsafe.json")); !os.IsNotExist(err) {
		t.Fatal("blocked plan produced a capture")
	}
}
