//go:build dm8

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
	"github.com/whynpc9/dbark/internal/testkit"
)

// F08 exercises all consumers of the mapping, including the target ledger,
// resumed DDL reconciliation and a fresh, independent scan by the verifier.
func TestScopeSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-scope")
	}
	dest := testkit.StartDM8(t)
	dsn, root := dest.Gateway(t)
	m := prepare(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, root)
	long := strings.Repeat("记录", 23)
	key := strings.Repeat("编号", 22)
	m.db.SQL(t, `USE dbark8
GO
CREATE SCHEMA sales
GO
CREATE SCHEMA archive
GO
CREATE TABLE sales.[select] (id int primary key)
CREATE TABLE archive.[select] (id int primary key)
INSERT sales.[select] VALUES (11)
INSERT archive.[select] VALUES (22)
CREATE TABLE sales.[`+long+`] ([`+key+`] int primary key, tm time(7))
INSERT sales.[`+long+`] VALUES (7,'23:59:59.9999999'),(8,NULL),(9,'00:00:00')
CREATE SEQUENCE sales.seq
CREATE TABLE archive.child (id int primary key, fid int CONSTRAINT fk REFERENCES sales.[select](id),
 n int CONSTRAINT df DEFAULT (NEXT VALUE FOR sales.seq))
GO
CREATE VIEW archive.v AS SELECT a.id FROM archive.[select] a JOIN sales.[select] b ON a.id=b.id`)
	m.dir = t.TempDir()
	writeFile(t, m.file("freeze.json"), []byte(m.proof))
	base, _, _ := strings.Cut(m.yaml, "policy: {type_approvals:")
	base = strings.Replace(base, "security: {", "security: {spool_dir: scratch, ", 1)
	base = strings.Replace(base, "schemas: [dbo]", "schemas: [sales, archive]", 1)
	base = strings.Replace(base, dboMapping, "", 1)
	expected := []catalog.Key{
		{Schema: "dbo", Name: "empty8", Kind: "table"}, {Schema: "dbo", Name: `order"line]s`, Kind: "table"},
		{Schema: "sales", Name: "select", Kind: "table"}, {Schema: "archive", Name: "select", Kind: "table"},
		{Schema: "sales", Name: long, Kind: "table"}, {Schema: "sales", Name: "seq", Kind: "sequence"},
		{Schema: "archive", Name: "child", Kind: "table"}, {Schema: "archive", Name: "v", Kind: "view"},
		{Schema: "archive", Name: "fk", Kind: "foreign_key_constraint", Parent: "child"},
		{Schema: "archive", Name: "df", Kind: "default_constraint", Parent: "child"},
	}
	encode := func(v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	writeConfig := func(list []catalog.Key, mapping []config.SchemaMapping, policy map[string]any) {
		t.Helper()
		m.yaml = strings.Replace(base, "source: {", "source: {expected_objects: "+encode(list)+", ", 1)
		if mapping != nil {
			m.yaml = strings.Replace(m.yaml, "target: {", "target: {schema_mappings: "+encode(mapping)+", ", 1)
		}
		m.yaml += "policy: " + encode(policy) + "\n"
		writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	}
	policy := map[string]any{}
	writeConfig(expected[1:], nil, policy)
	m.cli(t, 3, "inspect", "--config", "migration.yaml", "--out", "mismatch.json")
	bad, err := catalog.Read(m.file("mismatch.json"))
	if err != nil || bad.Complete || !slices.Equal(bad.Discovery.Unexpected, expected[:1]) {
		t.Fatal("hidden checklist mismatch", err)
	}
	writeConfig(expected, nil, policy)
	m.cli(t, 0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	inv, err := catalog.Read(m.file("inv.json"))
	if err != nil || !inv.Complete || len(inv.Objects) != 8 {
		t.Fatal("unexpected inventory", err, inv.Gaps)
	}
	// Simulate a different inspection host while keeping the actual target
	// profile. Capture, apply, resume and verify will re-inspect locally.
	platform := "windows/amd64"
	if inv.Discovery.Environment.ClientPlatform == platform {
		platform = "linux/amd64"
	}
	inv.Discovery.Environment.ClientPlatform = platform
	remote, err := catalog.Seal(inv.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, m.file("remote.json"), []byte(encode(remote)))
	makePlan := func(dir string, code int) plan.Plan {
		t.Helper()
		out := m.cli(t, code, "plan", "--config", "migration.yaml", "--inventory", "remote.json", "--out", dir)
		var h struct {
			Hash string `json:"plan_hash"`
		}
		if json.Unmarshal([]byte(out), &h) != nil {
			t.Fatal("missing approval hash")
		}
		p, err := plan.Read(m.file(dir+"/plan.json"), h.Hash)
		if err != nil {
			t.Fatal(err)
		}
		if p.Scope.Environment.ClientPlatform != platform {
			t.Fatal("inspection platform disclosure lost")
		}
		return p
	}
	unmapped := makePlan("unmapped", 3)
	for _, o := range unmapped.Objects {
		if o.Name == "select" && !slices.Contains(o.Reasons, "name_collision") {
			t.Fatal("same-name tables combined")
		}
	}
	if readFile(t, m.file("unmapped/ddl.sql")) != "" {
		t.Fatal("unmapped schemas emitted DDL")
	}
	mappings := []config.SchemaMapping{{Source: "sales", Prefix: "s_"}, {Source: "archive", Prefix: "a_"}}
	prefix := config.Approval{Ref: "DB-13"}
	policy["prefix_approval"] = prefix
	writeConfig(expected, mappings, policy)
	review := makePlan("review", 3)
	refs := map[string][]string{"v": {`"DBARK_PROBE"."s_select"`, `"DBARK_PROBE"."a_select"`},
		"fk": {`"DBARK_PROBE"."s_select"`, `"DBARK_PROBE"."a_child"`},
		"df": {`"DBARK_PROBE"."s_seq"`, `"DBARK_PROBE"."a_child"`}}
	var exclusions []config.Exclusion
	var tr config.Transformation
	for _, o := range review.Objects {
		for _, target := range refs[o.Name] {
			if !slices.ContainsFunc(o.Bindings, func(b plan.Binding) bool { return b.Status == "mapped" && b.Target == target }) {
				t.Fatal("unbound reference", o.Name, target, o.Bindings)
			}
		}
		delete(refs, o.Name)
		switch o.Name {
		case long:
			tr = config.Transformation{TableID: o.StableID, Column: 2, Rule: plan.TruncateMicros, ApprovalRef: "DB-13-time"}
		case "select":
		default:
			if o.Decision == plan.Excluded {
				t.Fatal("implicit exclusion")
			}
			exclusions = append(exclusions, config.Exclusion{ObjectID: o.StableID, Reason: "separate deployment", Approval: config.Approval{Ref: "DB-13-exclude"}})
		}
	}
	if len(refs) > 0 || len(exclusions) != 5 || review.Scope.Prefix == nil || review.Scope.Prefix.Approved {
		t.Fatal("missing review scope")
	}
	prefix.Hash = review.Scope.Prefix.Hash
	policy["prefix_approval"] = prefix
	policy["exclusions"] = exclusions
	policy["transformations"] = []config.Transformation{tr}
	writeConfig(expected, mappings, policy)
	draft := makePlan("draft", 3)
	for _, o := range draft.Objects {
		if o.Exclusion != nil {
			if o.Decision != plan.OverrideRequired || o.Exclusion.Approved {
				t.Fatal("draft allowed exclusion")
			}
			i := slices.IndexFunc(exclusions, func(e config.Exclusion) bool { return e.ObjectID == o.StableID })
			exclusions[i].Hash = o.Exclusion.Hash
		}
		if o.Name == long {
			policy["type_approvals"] = []string{o.TypeApprovalHash}
			tr.ApprovalHash = o.Mappings[1].Transform.ApprovalHash
			policy["transformations"] = []config.Transformation{tr}
		}
	}
	slices.Reverse(mappings)
	slices.Reverse(expected)
	slices.Reverse(exclusions)
	writeConfig(expected, mappings, policy)
	m.plan = makePlan("approved", 0)
	if len(m.plan.Tables()) != 3 || len(m.plan.Objects) != 8 || !m.plan.Scope.Prefix.Approved {
		t.Fatal("incorrect approved set")
	}
	var physical, pk string
	for _, o := range m.plan.Tables() {
		if o.Name == long {
			if !o.Names.Shortened || !o.Names.Columns[0].Shortened {
				t.Fatal("unmapped long names")
			}
			physical, pk = o.PhysicalName(), o.Physical().PrimaryKey[0]
		}
	}
	ddl := readFile(t, m.file("approved/ddl.sql"))
	if strings.Count(ddl, "CREATE TABLE") != 3 || strings.Contains(ddl, "a_child") || strings.Contains(ddl, "s_seq") || physical == "" {
		t.Fatal("incorrect DDL scope")
	}
	dest.AssertSQL(t, `NOT EXISTS(SELECT 1 FROM DBA_OBJECTS WHERE OWNER='DBARK_PROBE' AND OBJECT_TYPE='TABLE')`)
	sealed := m.capture(t, "capture.json", 0)
	if len(sealed.Tables) != 3 {
		t.Fatal("captured excluded object")
	}
	writeFile(t, m.file("tampered.yaml"), []byte(strings.Replace(m.yaml, "separate deployment", "silently omitted", 1)))
	m.cli(t, 7, append(m.applyArgs("tampered"), "--config", "tampered.yaml")...)
	m.cli(t, 0, m.applyArgs("run")...)
	if err := os.Rename(m.file("approved"), m.file("plan")); err != nil {
		t.Fatal(err)
	}
	m.cli(t, 7, "resume", "--run-dir", "run", "--config", "tampered.yaml")
	m.cli(t, 0, "resume", "--run-dir", "run")
	dest.AssertSQL(t, `(SELECT COUNT(*) FROM DBA_TABLES WHERE OWNER='DBARK_PROBE')=8
 AND EXISTS (SELECT 1 FROM DBARK_PROBE."s_select" WHERE "id"=11)
 AND EXISTS (SELECT 1 FROM DBARK_PROBE."a_select" WHERE "id"=22)
 AND EXISTS (SELECT 1 FROM DBARK_PROBE."`+physical+`" WHERE "`+pk+`"=7 AND TO_CHAR("tm",'HH24:MI:SS.FF6')='23:59:59.999999')`)
	r := m.verify(t, 0)
	if !r.ScopeComplete || r.Scope.Basis != "operator_checklist" || len(r.Scope.Expected) != 10 || len(r.Scope.Outside) != 2 ||
		len(r.Scope.Approved) != 3 || len(r.Exclusions) != 5 || len(r.Excluded) != 5 || r.Coverage.Matched != 3 ||
		r.Conclusion != "passed_with_approved_changes" || len(r.LossReport) != 1 || r.LossReport[0].Affected != 1 ||
		!slices.Contains(r.EnvironmentUnverified, "target_log_capacity") {
		t.Fatal("scope report incorrect")
	}
	for _, e := range r.Exclusions {
		if !e.Approved || !slices.Contains(r.Excluded, e.ObjectID) || !slices.Contains(exclusions, config.Exclusion{
			ObjectID: e.ObjectID, Reason: e.Reason, Approval: config.Approval{Ref: e.Ref, Hash: e.Hash}}) {
			t.Fatal("incomplete exclusion metadata")
		}
	}
	dest.Admin(t, `INSERT INTO DBARK_PROBE."a_select" VALUES (99); COMMIT;`)
	if failed := m.verify(t, 6); failed.ScopeComplete || len(failed.Exclusions) != 5 {
		t.Fatal("reported incomplete scope as complete")
	}
}
