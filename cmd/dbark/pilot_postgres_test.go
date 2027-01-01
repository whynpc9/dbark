package main_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

const pgPilotSeed = 2801

func pgPilotDB(t *testing.T) testkit.Database {
	t.Helper()
	db := testkit.StartDatabase(t, "postgresql")
	db.SQL(t, strings.ReplaceAll(readFile(t, pilotDir+"postgresql.sql"), "{{seed}}", strconv.Itoa(pgPilotSeed)))
	db.SQL(t, `CREATE ROLE reader25 LOGIN PASSWORD '`+db.Password+`';
GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO reader25;
GRANT USAGE ON SCHEMA src, refused, bulk28 TO reader25;
GRANT SELECT ON ALL TABLES IN SCHEMA src, refused, bulk28 TO reader25;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA src TO reader25;`)
	if db.SQL(t, readFile(t, pilotDir+"postgresql-golden.sql")) != "t" {
		t.Fatal("psql disagrees with the pilot golden values")
	}
	return db
}

func pgPilotPlan(t *testing.T, db testkit.Database, bin testkit.Binary, dsn, ca, schemas string) (*migration, catalog.Inventory) {
	t.Helper()
	m := pgMigration(t, db, bin, "dbark_probe", dsn, ca)
	var keys []catalog.Key
	if json.Unmarshal([]byte(readFile(t, pilotDir+"postgresql-objects.json")), &keys) != nil || len(keys) != 24 || catalog.NormalizeKeys(keys) != nil {
		t.Fatal("bad PostgreSQL operator checklist")
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		t.Fatal(err)
	}
	before, _, _ := strings.Cut(m.yaml, "  schemas:")
	_, after, _ := strings.Cut(m.yaml, "target:")
	m.yaml = before + fmt.Sprintf("  schemas: [%s]\n  expected_objects: %s\ntarget:", schemas, raw) + after
	m.yaml = strings.Replace(m.yaml, "workers: 1, batch_rows: 1", "workers: 2, batch_rows: 2", 1)
	m.yaml = strings.Replace(m.yaml, "level: full", "level: full, views: result_validated", 1)
	if schemas == "bulk28" {
		m.yaml = strings.Replace(m.yaml, "source: src", "source: bulk28", 1)
	}
	key, err := base64.StdEncoding.DecodeString(os.Getenv("KEY8"))
	if err != nil || len(key) != 32 {
		t.Fatal("bad test encryption key")
	}
	m.private = append(m.private, string(key), "00ff0100", "00112233-4455-6677-8899-aabbccddeeff")
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.cli(t, 0, "check-config", "--config", "migration.yaml")
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	inv, err := catalog.Read(m.file("inv.json"))
	if err != nil || !inv.Complete || inv.Discovery == nil || !slices.Equal(inv.Discovery.Database, keys) || !slices.Equal(inv.Discovery.Expected, keys) {
		t.Fatal("independent PostgreSQL checklist mismatch", err)
	}
	return m, inv
}

func (m *migration) pgPilotFreeze(t *testing.T, inv catalog.Inventory) {
	t.Helper()
	raw, err := json.Marshal(capture.Freeze{FormatVersion: 1, Level: "frozen_writes", Description: "NEVER_LOG rehearsal 28",
		ServerFingerprint: inv.Source.ServerFingerprint, Database: inv.Source.Database, FrozenAt: time.Now().UTC(),
		WritesStopped: true, Drained: true, SchemaFrozen: true})
	if err != nil {
		t.Fatal(err)
	}
	m.proof = string(raw)
	m.pgFreezeSequences(t)
}

// These cases are also runnable on public CI without the private driver.
func TestPilotPostgresRefusals(t *testing.T) {
	db := pgPilotDB(t)
	bin := testkit.Build(t, "dbark")
	t.Run("scope", func(t *testing.T) {
		m, inv := pgPilotPlan(t, db, bin, "", "", "src, refused, bulk28")
		p := m.pgPlan(t, "draft", 3)
		if len(p.Objects) != 24 || readFile(t, m.file("draft/ddl.sql")) != "" {
			t.Fatal("partial executable DDL or missing objects")
		}
		want := map[string]string{"src.account28": "name_collision", "refused.account28": "name_collision",
			"refused.Fold28": "name_collision", "refused.fold28": "name_collision", "refused.partial28": "filtered_index",
			"refused.bias28()": "unsupported", "refused.unsafe_view28": "dependency", "refused.unsafe28": "", "refused.qty": ""}
		fn := catalog.Key{Kind: "routine", Schema: "refused", Name: "bias28()"}.ID(inv.Source)
		for _, o := range p.Objects {
			key := o.Schema + "." + o.Name
			reason, ok := want[key]
			if !ok {
				continue
			}
			delete(want, key)
			if o.Decision != plan.Blocked || len(o.Reasons) == 0 || !strings.Contains(strings.Join(o.Reasons, " "), reason) {
				t.Errorf("missing refusal for %s %s %v", key, o.Decision, o.Reasons)
			}
			if (o.Name == "unsafe28" || o.Name == "qty" || o.Name == "unsafe_view28") && !slices.ContainsFunc(o.Dependencies, func(d catalog.Dependency) bool { return d.ObjectID == fn }) {
				t.Errorf("lost routine dependency of %s", key)
			}
		}
		if len(want) > 0 {
			t.Fatal("absent controls", want)
		}
		m.cli(t, 3, "capture", "--plan", "draft/plan.json", "--expected-plan-hash", p.PlanHash, "--freeze-evidence", "freeze.json", "--out", "bad.json")
		if _, err := os.Stat(m.file("bad.json")); !os.IsNotExist(err) {
			t.Fatal("unsafe capture published")
		}
		// New and missing objects must be diagnosed, even outside a selected schema.
		changed := strings.Replace(m.yaml, "limits28", "absent28", 1)
		writeFile(t, m.file("migration.yaml"), []byte(changed))
		m.cli(t, 3, "inspect", "--config", "migration.yaml", "--out", "gap.json")
		gap, err := catalog.Read(m.file("gap.json"))
		if err != nil || gap.Complete || len(gap.Discovery.Missing) != 1 || len(gap.Discovery.Unexpected) != 1 || gap.Discovery.Missing[0].Name != "absent28" || gap.Discovery.Unexpected[0].Name != "limits28" {
			t.Fatal("mismatched checklist accepted")
		}
	})
	t.Run("contracts", func(t *testing.T) {
		db := pgSource25(t)
		db.SQL(t, `CREATE TABLE src.heap28 (qty integer);
 CREATE VIEW src.lines28 AS SELECT id FROM src.empty25;
 GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;`)
		m := pgMigration(t, db, bin, "dbark_probe", "", "")
		m.pgInspectAll(t)
		m.plan = m.pgPlan(t, "approved", 0)
		for _, tc := range []struct{ file, from, to string }{
			{"plan.json", "view_subset_v1", "view_subset_v2"},
			{"plan.json", "dbark_probe", "other_role"},
			{"ddl.sql", "CREATE TABLE", "CREATE TEMP TABLE"},
		} {
			path := m.file("approved/" + tc.file)
			original := readFile(t, path)
			changed := strings.ReplaceAll(original, tc.from, tc.to)
			if changed == original {
				t.Fatal("missing tamper point", tc.from)
			}
			writeFile(t, path, []byte(changed))
			m.capture(t, "bad.json", 7)
			writeFile(t, path, []byte(original))
		}
		m.cli(t, 7, "capture", "--plan", "approved/plan.json", "--expected-plan-hash", strings.Repeat("a", 64), "--freeze-evidence", "freeze.json", "--out", "bad.json")
		if _, err := os.Stat(m.file("bad.json")); !os.IsNotExist(err) {
			t.Fatal("tampered plan led to a capture")
		}
		writeFile(t, m.file("migration.yaml"), []byte(strings.Replace(m.yaml, "level: full", "level: sampled", 1)))
		if p := m.pgPlan(t, "sampled", 3); !slices.Contains(p.Blockers, "unsupported_route_policy") {
			t.Fatal("sampled plan not blocked", p.Blockers)
		}
		for _, tc := range []struct{ name, yaml, reason string }{
			{"direct", m.yaml + "policy: {no_stable_key: table_generation}\n", "integer_primary_key_required"},
			{"long", strings.Replace(m.yaml, "{source: src}", "{source: src, prefix: "+strings.Repeat("宽", 21)+"}", 1), "target_identifier"},
		} {
			writeFile(t, m.file("migration.yaml"), []byte(tc.yaml))
			p := m.pgPlan(t, tc.name, 3)
			if !slices.ContainsFunc(p.Objects, func(o plan.Entry) bool {
				return o.Name == "heap28" && o.Decision == plan.Blocked && slices.Contains(o.Reasons, tc.reason)
			}) || strings.Contains(readFile(t, m.file(tc.name+"/ddl.sql")), "heap28") {
				t.Fatal("missing policy refusal", tc.name, p.Blockers)
			}
		}
	})
	t.Run("disabled_fk", func(t *testing.T) {
		db := pgStructureSource(t)
		db.SQL(t, "ALTER TABLE src.child27 DISABLE TRIGGER ALL;")
		m := pgMigration(t, db, bin, "dbark_probe", "", "")
		inv := m.pgInspectAll(t)
		if !slices.ContainsFunc(inv.Objects, func(o catalog.Object) bool {
			return o.Name == "link27" && o.Rule != nil && o.Rule.Rejected == "partial_action_or_trigger_mode"
		}) {
			t.Fatal("disabled FK enforcement invisible in inventory")
		}
		p := m.pgPlan(t, "disabled", 3)
		if !slices.ContainsFunc(p.Objects, func(o plan.Entry) bool {
			return o.Name == "link27" && o.Decision == plan.Blocked
		}) {
			t.Fatal("disabled FK passed planning")
		}
	})
	t.Run("oversize", func(t *testing.T) {
		m, inv := pgPilotPlan(t, db, bin, "", "", "bulk28")
		m.plan = m.pgPlan(t, "approved", 0)
		m.pgPilotFreeze(t, inv)
		m.capture(t, "bad.json", 3)
		if _, err := os.Stat(m.file("bad.json")); !os.IsNotExist(err) {
			t.Fatal("oversize value sealed")
		}
	})
}
