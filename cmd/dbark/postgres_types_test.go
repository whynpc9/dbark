package main_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

func (m *migration) pgInspectAll(t *testing.T) catalog.Inventory {
	t.Helper()
	a, b := strings.Index(m.yaml, "  expected_objects:"), strings.Index(m.yaml, "target:")
	m.yaml = m.yaml[:a] + m.yaml[b:]
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	inv, err := catalog.Read(m.file("inv.json"))
	if err != nil || !inv.Complete || inv.FormatVersion != catalog.PostgresStructureVersion {
		t.Fatal("typed catalog", err, inv.Gaps)
	}
	m.proof = `{"format_version":1,"level":"frozen_writes","epoch":"NEVER_LOG freeze 26","database":"postgres","server_fingerprint":"` + inv.Source.ServerFingerprint + `","frozen_at":"2026-01-01T00:00:00Z","writes_stopped":true,"transactions_drained":true,"schema_frozen":true}`
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	return inv
}

func (m *migration) pgPlan(t *testing.T, name string, code int) plan.Plan {
	t.Helper()
	out := m.cli(t, code, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", name)
	var h struct {
		Hash string `json:"plan_hash"`
	}
	if json.Unmarshal([]byte(out), &h) != nil {
		t.Fatal("plan header")
	}
	p, err := plan.Read(m.file(name+"/plan.json"), h.Hash)
	if err != nil || p.Rules != plan.KingbaseStructureRules || p.FormatVersion != plan.PostgresStructureVersion || p.Executable != (code == 0) {
		t.Fatal("typed plan", err)
	}
	return p
}

func (m *migration) pgApproveChanges(t *testing.T, want int) {
	t.Helper()
	m.pgApproveActions(t, want, "flatten_hierarchy", "remap_numeric")
}

func (m *migration) pgApproveActions(t *testing.T, want int, actions ...string) {
	t.Helper()
	m.pgInspectAll(t)
	base := m.yaml
	for step, name := range []string{"review", "requested", "approved"} {
		code := 3
		if step == 2 {
			code = 0
		}
		p := m.pgPlan(t, name, code)
		var requests []config.StructureApproval
		for _, o := range p.Objects {
			if o.Decision == plan.Blocked || o.Decision == plan.Unverified {
				t.Fatalf("%s %v %v %+v", o.Name, o.Reasons, p.Target.Missing, o.Conversion)
			}
			for _, change := range o.Changes {
				if !slices.Contains(actions, change.Action) || change.Approved != (step == 2) || (change.Hash == "") != (step == 0) {
					t.Fatal("unreviewed change", change)
				}
				requests = append(requests, config.StructureApproval{ObjectID: o.StableID, Column: change.Column, Action: change.Action, Approval: config.Approval{Ref: "PG-26", Hash: change.Hash}})
			}
		}
		if len(requests) != want {
			t.Fatalf("expected %d changes, got %d", want, len(requests))
		}
		if step == 2 {
			m.plan = p
			return
		}
		raw, err := json.Marshal(requests)
		if err != nil {
			t.Fatal(err)
		}
		m.yaml = base + "policy: {structure_approvals: " + string(raw) + "}\n"
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	}
}

func TestPostgresKingbaseSpecialTypes(t *testing.T) {
	db := pgSource25(t)
	db.SQL(t, `CREATE EXTENSION hstore;
CREATE TYPE src.color AS ENUM('green','red');
CREATE DOMAIN src.positive AS int CHECK(VALUE>0);
CREATE TYPE src.card AS (rank26 int, suit text);
CREATE TABLE src.features26 (id int PRIMARY KEY, xs int[][], span int4range, spans int4multirange,
 color src.color, pos src.positive, card src.card, extra public.hstore, ref oid, ordinary int);
CREATE SCHEMA outside26;
CREATE TABLE src.partial26(id int PRIMARY KEY);
CREATE TABLE outside26.child26() INHERITS(src.partial26);
GRANT SELECT ON ALL TABLES IN SCHEMA src TO reader25;
SELECT lo_from_bytea(123456,decode('0001ff','hex'));
SELECT lo_create(123457);
GRANT SELECT ON pg_catalog.pg_largeobject TO reader25;`)
	m := pgMigration(t, db, testkit.Build(t, "dbark"), "dbark_probe", "", "")
	inv := m.pgInspectAll(t)
	lo := inv.Discovery.LargeObjects
	if len(lo) != 2 || lo[0].OID != 123456 || lo[0].Bytes == nil || *lo[0].Bytes != 3 || lo[1].Bytes == nil || *lo[1].Bytes != 0 {
		t.Fatal("orphan and empty large object inventory", lo)
	}
	p := m.pgPlan(t, "blocked", 3)
	if !slices.Contains(p.Blockers, "large_object_content_mapping_required") {
		t.Fatal(p.Blockers)
	}
	var types, partial bool
	for _, o := range p.Objects {
		switch o.Name {
		case "features26":
			types = true
			for i, want := range []string{"builtin", "array", "range", "multirange", "enum", "domain", "composite", "extension", "oid", "builtin"} {
				c := o.Columns[i].Postgres
				if c == nil || c.Family != want || c.OIDCandidate != (want == "oid") || want != "builtin" && (c.Semantics == "" || o.Mappings[i].Decision != plan.Blocked) {
					t.Errorf("%d %s %+v", i, want, c)
				}
			}
			if o.Columns[1].Postgres.Dimensions != 2 || o.Columns[3].Postgres.Element != "integer" || !strings.HasPrefix(o.Columns[7].Postgres.Extension, "hstore@") {
				t.Fatal("missing dependencies")
			}
		case "partial26":
			partial = slices.Contains(o.Reasons, "partial_postgresql_hierarchy")
		}
	}
	if !types || !partial {
		t.Fatal("missing blocked table or partial hierarchy")
	}
	db.SQL(t, "REVOKE SELECT ON pg_catalog.pg_largeobject FROM reader25")
	m.cli(t, 3, "inspect", "--config", "migration.yaml", "--out", "limited.json")
	limited, err := catalog.Read(m.file("limited.json"))
	if err != nil || limited.Complete || len(limited.Discovery.LargeObjects) != 2 || limited.Discovery.LargeObjects[0].Bytes != nil ||
		!slices.ContainsFunc(limited.Gaps, func(g catalog.Gap) bool { return g.Reason == "large_object_content_not_visible" }) {
		t.Fatal("lost large object permission gap", err)
	}
}

func TestPostgresKingbaseUnsupportedValues(t *testing.T) {
	db := pgSource25(t)
	db.SQL(t, `CREATE TABLE src.limits26(id int PRIMARY KEY,n numeric,ts timestamp,txt text);
GRANT SELECT ON src.limits26 TO reader25;
INSERT INTO src.limits26 VALUES(1,NULL,NULL,NULL);`)
	m := pgMigration(t, db, testkit.Build(t, "dbark"), "dbark_probe", "", "")
	m.pgInspectAll(t)
	m.plan = m.pgPlan(t, "approved", 0)
	for name, set := range map[string]string{"positive": "n='Infinity'", "negative": "n='-Infinity'", "date": "ts='infinity'", "oversize": "txt=repeat('x',1048576)"} {
		db.SQL(t, "UPDATE src.limits26 SET "+set)
		m.capture(t, name+".json", 3)
		if _, err := os.Stat(m.file(name + ".json")); !os.IsNotExist(err) {
			t.Fatal("sealed unsupported value", name)
		}
		db.SQL(t, "UPDATE src.limits26 SET n=NULL,ts=NULL,txt=NULL")
	}
	m.capture(t, "ok.json", 0)
}

func TestPostgresKingbaseBasicCompatibility(t *testing.T) {
	db := pgSource25(t)
	m := pgMigration(t, db, testkit.Build(t, "dbark"), "dbark_probe", "", "")
	c, err := config.Load(m.file("migration.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := source.Open(source.Postgres, db.DSN("reader25", db.Password), db.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	inv, err := catalog.InspectBasicPostgres(t.Context(), src, c.Source.Schemas, c.Source.ExpectedObjects)
	if err != nil || inv.FormatVersion != catalog.ViewVersion {
		t.Fatal("basic inventory", err)
	}
	r, err := profile.Read(c.Target.ProfileFile)
	if err != nil {
		t.Fatal(err)
	}
	m.plan, err = plan.Build(inv, c, r)
	if err != nil || !m.plan.Executable || m.plan.Rules != plan.KingbaseRules || m.plan.Publish(m.file("approved")) != nil {
		t.Fatal("v10 publication", err)
	}
	m.proof = `{"format_version":1,"level":"frozen_writes","epoch":"NEVER_LOG basic","database":"postgres","server_fingerprint":"` + inv.Source.ServerFingerprint + `","frozen_at":"2026-01-01T00:00:00Z","writes_stopped":true,"transactions_drained":true,"schema_frozen":true}`
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	if m.capture(t, "basic.json", 0).Encoding != "postgresql_basic_v1" {
		t.Fatal("upgraded an existing contract")
	}
	db.SQL(t, `UPDATE src."sale""25" SET amount='NaN' WHERE id=0`)
	m.capture(t, "nan.json", 3)
}
