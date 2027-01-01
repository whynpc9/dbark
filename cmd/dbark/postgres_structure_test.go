package main_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/testkit"
)

func pgStructureSource(t *testing.T) testkit.Database {
	t.Helper()
	db := pgSource25(t)
	db.SQL(t, `CREATE SEQUENCE src.shared27 AS integer INCREMENT 3 START 5 MINVALUE 2 MAXVALUE 2000 CACHE 4;
CREATE SEQUENCE src.fresh27 AS bigint START 123;
CREATE TABLE src.parent27 (
 id int PRIMARY KEY DEFAULT nextval('src.shared27'), qty int NOT NULL DEFAULT 7,
 extra int, alt int, total int GENERATED ALWAYS AS (qty + 2) STORED,
 CONSTRAINT check27 CHECK(qty >= 0), CONSTRAINT normal27 UNIQUE NULLS DISTINCT(extra),
 CONSTRAINT strict27 UNIQUE NULLS NOT DISTINCT (qty,alt));
CREATE INDEX qty27 ON src.parent27(qty DESC,id);
CREATE TABLE src.pair27(a int,b smallint, PRIMARY KEY(b,a), UNIQUE NULLS NOT DISTINCT (a,b));
CREATE TABLE src.ref27(id int PRIMARY KEY,a int,b smallint,FOREIGN KEY (b,a) REFERENCES src.pair27(b,a));
INSERT INTO src.pair27 VALUES(1,2),(1,3);
INSERT INTO src.ref27 VALUES(3,1,2);
CREATE TABLE src.child27(id int PRIMARY KEY DEFAULT nextval('src.shared27'), parent_id int,
 CONSTRAINT link27 FOREIGN KEY (parent_id) REFERENCES src.parent27(id) ON DELETE CASCADE);
ALTER TABLE src.child27 ADD CONSTRAINT late27 CHECK (parent_id > 0) NOT VALID;
INSERT INTO src.parent27(extra,alt) VALUES (NULL,NULL),(NULL,1);
INSERT INTO src.child27 VALUES(101,5),(900,8);
CREATE VIEW src.v27 AS SELECT p.id, p.total, c.id AS child FROM src.parent27 p JOIN src.child27 c ON p.id=c.parent_id WHERE p.qty>0;
CREATE VIEW src.vv27 AS SELECT id, total FROM src.v27;
CREATE VIEW src.aggregate27 AS SELECT a,count(*) AS n,sum(a) AS total FROM src.pair27 GROUP BY a;
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA src TO reader25;`)
	return db
}

func TestPostgresKingbaseStructureInventory(t *testing.T) {
	m := pgMigration(t, pgStructureSource(t), testkit.Build(t, "dbark"), "dbark_probe", "", "")
	inv := m.pgInspectAll(t)
	seen := map[string]catalog.Object{}
	for _, o := range inv.Objects {
		if o.Parent == "" || o.Kind != structure.Default {
			seen[o.Name] = o
		}
	}
	g := seen["shared27"].Generator
	if g == nil || !g.Cached || g.CacheSize == nil || *g.CacheSize != 4 || len(g.Uses) != 2 || g.Increment != "3" ||
		seen["normal27"].Rule == nil || seen["normal27"].Rule.Nulls != "nulls_distinct" || seen["strict27"].Rule == nil || seen["strict27"].Rule.Nulls != structure.NotDistinct ||
		seen["link27"].Rule == nil || seen["link27"].Rule.Reference.Delete != "CASCADE" || seen["check27"].Rule == nil || seen["check27"].Rule.Expression == nil ||
		seen["late27"].Rule == nil || !seen["late27"].Rule.Untrusted || seen["parent27"].Columns[4].Generated == nil ||
		seen["v27"].View == nil || len(seen["v27"].Dependencies) < 2 || seen["qty27"].Rule == nil || !seen["qty27"].Rule.Keys[0].Descending {
		t.Fatal("missing PG declarations", seen)
	}
}

func TestPostgresKingbaseStructureRefusals(t *testing.T) {
	db := pgSource25(t)
	db.SQL(t, `CREATE SCHEMA other27;
CREATE FUNCTION other27.bias() RETURNS int LANGUAGE sql IMMUTABLE AS 'select 1';
CREATE TABLE src.risk27(id int PRIMARY KEY, a int DEFAULT other27.bias(), label text,
 CONSTRAINT unsafe27 CHECK (a > other27.bias()));
CREATE VIEW src.unsafe_view27 AS SELECT id,other27.bias() AS a FROM src.risk27;
CREATE UNIQUE INDEX partial27 ON src.risk27(a) WHERE a IS NOT NULL;
CREATE UNIQUE INDEX expression27 ON src.risk27((a+1));
CREATE UNIQUE INDEX collation27 ON src.risk27(label);
CREATE SEQUENCE src.down27 INCREMENT -1;
CREATE SEQUENCE src.cycle27 CYCLE;
CREATE SEQUENCE src.outside27;
CREATE TABLE other27.consumer(id bigint DEFAULT nextval('src.outside27'));
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA src TO reader25;`)
	m := pgMigration(t, db, testkit.Build(t, "dbark"), "dbark_probe", "", "")
	m.pgInspectAll(t)
	p := m.pgPlan(t, "blocked", 3)
	want := map[string]string{"partial27": "filtered", "expression27": "expression_index", "collation27": "collation", "down27": "increment", "cycle27": "cyclic", "outside27": "consumer", "a": "outside_scope_dependency", "unsafe27": "outside_scope_dependency", "unsafe_view27": "outside_scope_dependency"}
	for _, o := range p.Objects {
		if reason, ok := want[o.Name]; ok {
			if o.Decision != plan.Blocked || !strings.Contains(strings.Join(o.Reasons, " "), reason) || reason == "outside_scope_dependency" && !slices.ContainsFunc(o.Bindings, func(b plan.Binding) bool { return b.Status == "outside_scope" }) {
				t.Errorf("unsafe %s %s %v %v", o.Name, o.Decision, o.Reasons, o.Bindings)
			}
			delete(want, o.Name)
		}
	}
	if len(want) > 0 {
		t.Fatal("missing decisions", want)
	}
}

func (m *migration) pgFreezeSequences(t *testing.T) {
	t.Helper()
	var proof capture.Freeze
	if err := json.Unmarshal([]byte(m.proof), &proof); err != nil {
		t.Fatal(err)
	}
	proof.GeneratorsFrozen = true
	proof.SequenceUsage = map[string]string{}
	for _, o := range m.plan.Generators() {
		use := "catalog_defaults_only"
		if len(o.Counter.Bindings) == 0 {
			use = "direct_calls_no_other_bindings"
		}
		proof.SequenceUsage[o.StableID] = use
	}
	raw, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	m.proof = string(raw)
	writeFile(t, m.file("freeze.json"), raw)
}

func TestPostgresKingbaseStructureCapture(t *testing.T) {
	m := pgMigration(t, pgStructureSource(t), testkit.Build(t, "dbark"), "dbark_probe", "", "")
	m.pgApproveActions(t, 2, "accept_nulls", "validate")
	m.capture(t, "missing.json", 3)
	m.pgFreezeSequences(t)
	before := m.db.SQL(t, "SELECT last_value,is_called FROM src.shared27; SELECT last_value,is_called FROM src.fresh27")
	sealed := m.capture(t, "capture.json", 0)
	if len(sealed.Generators) != 2 || len(sealed.Views) != 3 || sealed.Views[0].Rows+sealed.Views[1].Rows+sealed.Views[2].Rows != 5 {
		t.Fatal("missing declarations or view results")
	}
	if m.db.SQL(t, "SELECT last_value,is_called FROM src.shared27; SELECT last_value,is_called FROM src.fresh27") != before {
		t.Fatal("capture allocated a number")
	}
	for i, g := range m.plan.Generators() {
		pos, next := sealed.Epoch.Positions[i], sealed.Generators[i]
		if g.Name == "fresh27" {
			if pos.Called || *pos.Current != 123 || next.Next != 123 || next.Maximum != nil {
				t.Fatal("unused", next)
			}
		} else if len(g.Counter.Bindings) != 2 || !pos.Called || *pos.Current != 14 || next.Next != 902 || *next.Maximum != 900 {
			t.Fatal("shared allocation", pos, next, g.Counter)
		}
	}
}

func TestPostgresKingbaseStructureGates(t *testing.T) {
	db := pgSource25(t)
	db.SQL(t, `CREATE SEQUENCE src.limited27 AS integer MAXVALUE 3 START 1;
 CREATE TABLE src.gate27(id int PRIMARY KEY DEFAULT nextval('src.limited27'),v int);
 CREATE UNIQUE INDEX changed27 ON src.gate27(v) NULLS NOT DISTINCT;
 GRANT SELECT ON src.gate27 TO reader25;`)
	m := pgMigration(t, db, testkit.Build(t, "dbark"), "dbark_probe", "", "")
	m.pgApproveActionsAfterGrant(t)
	m.pgFreezeSequences(t)
	for _, o := range m.plan.Objects {
		if o.Name == "changed27" && (!o.BehaviorChanged || !o.Changes[0].Approved || o.Changes[0].Action != "accept_nulls") {
			t.Fatal("missing approval")
		}
	}
	c, err := config.Load(m.file("migration.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := profile.Read(c.Target.ProfileFile)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := catalog.Read(m.file("inv.json"))
	if err != nil {
		t.Fatal(err)
	}
	delete(r.Profile.Capabilities, "kingbase_structure_v3")
	draft, err := plan.Build(inv, c, r)
	if err != nil || draft.Executable || !slices.Contains(draft.Target.Missing, "kingbase_structure_v3") {
		t.Fatal("missing evidence gate", err)
	}
	db.SQL(t, "SELECT setval('src.limited27',3,true);")
	m.capture(t, "exhausted.json", 3)
	db.SQL(t, "SELECT setval('src.limited27',2,false);")
	if sealed := m.capture(t, "restarted.json", 0); sealed.Generators[0].Next != 2 {
		t.Fatal("lost is_called=false")
	}
	db.SQL(t, "ALTER SEQUENCE src.limited27 CACHE 2;")
	m.capture(t, "drift.json", 7)
}

func (m *migration) pgApproveActionsAfterGrant(t *testing.T) {
	t.Helper()
	a, b := strings.Index(m.yaml, "  expected_objects:"), strings.Index(m.yaml, "target:")
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml[:a]+m.yaml[b:]))
	m.cli(t, 3, "inspect", "--config", "migration.yaml", "--out", "missing.json")
	inv, err := catalog.Read(m.file("missing.json"))
	if err != nil || inv.Complete || !slices.ContainsFunc(inv.Gaps, func(g catalog.Gap) bool { return g.Reason == "sequence_state_not_visible" }) {
		t.Fatal("missing sequence privilege", err, inv.Gaps)
	}
	m.db.SQL(t, "GRANT SELECT ON SEQUENCE src.limited27 TO reader25;")
	m.pgApproveActions(t, 1, "accept_nulls")
}
