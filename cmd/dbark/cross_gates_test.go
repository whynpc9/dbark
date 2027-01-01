//go:build dm8 || kingbasees

package main_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
)

func (f crossFixture) rejectGaps(t *testing.T) {
	t.Helper()
	m := f.migration(t)
	m.yaml = strings.Replace(m.yaml, "target:", "  expected_objects: [{kind: table, schema: "+f.schema+", name: absent29}]\ntarget:", 1)
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
	m.cli(t, 3, "inspect", "--config", "migration.yaml", "--out", "gap.json")
	inv, err := catalog.Read(m.file("gap.json"))
	if err != nil || inv.Complete || inv.Discovery == nil || len(inv.Discovery.Missing) != 1 || len(inv.Discovery.Unexpected) == 0 || len(inv.Gaps) == 0 {
		t.Fatal("unchecked scope or permissions", err)
	}
	reasons := []string{"view_definition"}
	if f.schema == "src" {
		reasons = []string{"select", "row_level_security"}
	}
	for _, reason := range reasons {
		if !slices.ContainsFunc(inv.Gaps, func(g catalog.Gap) bool { return g.Reason == reason }) {
			t.Fatal("permission failure hidden by checklist mismatch", reason)
		}
	}
}

func (f crossFixture) rejectValues(t *testing.T, update, restore string, assignments map[string]string) {
	t.Helper()
	m := f.migration(t)
	m.crossApprove(t, m.crossInspect(t))
	for name, set := range assignments {
		t.Run(name, func(t *testing.T) {
			f.db.SQL(t, update+set)
			defer f.db.SQL(t, update+restore)
			m.capture(t, "bad.json", 3)
			if _, err := os.Stat(m.file("bad.json")); !os.IsNotExist(err) {
				t.Fatal("sealed unrepresentable value")
			}
		})
	}
	m.capture(t, "clean.json", 0)
}

func (f crossFixture) rejectObjects(t *testing.T, fn catalog.Key, expected map[string]string) {
	t.Helper()
	m := f.migration(t)
	m.yaml = strings.Replace(m.yaml, "schemas: ["+f.schema+"]", "schemas: ["+f.schema+",other29]", 1)
	inv := m.crossInspect(t)
	p := m.crossPlan(t, "refused")
	if p.Executable || readFile(t, m.file("refused/ddl.sql")) != "" {
		t.Fatal("partial executable DDL")
	}
	edges := 0
	untrusted := false
	for _, o := range p.Objects {
		name := o.Schema + "." + o.Name
		if reason, want := expected[name]; want {
			if o.Decision != plan.Blocked || !strings.Contains(strings.Join(o.Reasons, " "), reason) {
				t.Errorf("%s %s %v, expected blocked %s", name, o.Decision, o.Reasons, reason)
			}
			delete(expected, name)
		}
		if o.Name == "old29" {
			untrusted = slices.ContainsFunc(o.Changes, func(c plan.StructureChange) bool { return c.Action == "validate" && !c.Approved })
			if !untrusted {
				t.Fatal("untrusted CHECK silently enabled")
			}
		}
		if o.Name == "partial29" && !slices.Contains(o.Reasons, "collation_case_accent_or_padding_unverified") && !slices.Contains(o.Reasons, "index_comparison_unverified") {
			t.Error("text comparison not independently gated", o.Reasons)
		}
		if o.Name == "uses29" || o.Name == "function29" || o.Name == "qty" || o.Name == "def29" {
			if o.Rule == nil && o.Kind != "view" {
				continue
			}
			if o.Decision != plan.Blocked || !slices.ContainsFunc(o.Bindings, func(b plan.Binding) bool {
				return b.ObjectID == fn.ID(inv.Source) && (b.Status == "outside_scope" || b.Status == "unresolved")
			}) {
				t.Errorf("untracked routine dependency on %s: %v %v", o.Name, o.Reasons, o.Bindings)
			}
			edges++
		}
	}
	if !untrusted || edges != 3 || len(expected) != 0 {
		t.Fatal("missing objects or dependency edges", expected, edges)
	}
	m.cli(t, 3, "capture", "--plan", "refused/plan.json", "--expected-plan-hash", p.PlanHash, "--freeze-evidence", "freeze.json", "--out", "bad.json")
}

// The supplied file must match both the reviewed bytes and this route's
// physical namespace, output names and dependency set.
func (f crossFixture) checkOverrides(t *testing.T) {
	t.Helper()
	m := f.migration(t)
	inv := m.crossInspect(t)
	p := m.crossPlan(t, "draft")
	var approval config.ViewApproval
	var hashes []string
	for _, o := range p.Objects {
		if o.TypeApprovalHash != "" {
			hashes = append(hashes, o.TypeApprovalHash)
		}
		if o.Name != "review29" {
			continue
		}
		v := o.Conversion
		if v == nil || v.Failure == nil || v.Failure.Construct != "WITH" || len(v.Dependencies) != 1 {
			t.Fatal("missing CTE gate", v)
		}
		approval = config.ViewApproval{ID: o.StableID, SourceDigest: o.DefinitionDigest, Grammar: v.Grammar, Target: o.TargetName, Columns: v.Columns, Dependencies: v.Dependencies,
			Ref: "REVIEW-29", Reason: "inline a nonrecursive CTE", TestRecord: "CROSS-29"}
	}
	if p.Executable || approval.ID == "" {
		t.Fatal("unreviewed view")
	}
	doc, err := json.Marshal(struct {
		config.ViewApproval
		SQL string `json:"sql"`
	}{approval, `SELECT "id" FROM "` + f.namespace + `"."public29"`})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, m.file("review.json"), doc)
	m.yaml += "policy: {type_approvals: [" + strings.Join(hashes, ",") + "], view_overrides: [{file: review.json, sha256: " + artifact.SHA256(doc) + "}]}\n"
	m.plan = m.crossPlan(t, "approved")
	if !m.plan.Executable {
		t.Fatal("reviewed CTE did not compile", m.plan.Blockers)
	}
	m.crossFreeze(t, inv)
	m.capture(t, "clean.json", 0)
	for _, edit := range []struct{ file, from, to string }{
		{"review.json", "public29", "outside29"},
		{"approved/plan.json", "view_subset_v1", "other_grammar"},
		{"approved/plan.json", f.namespace, "other_role"},
		{"approved/plan.json", m.plan.Rules, "other_mapping"},
		{"approved/ddl.sql", "CREATE TABLE", "CREATE TEMP TABLE"},
	} {
		path := m.file(edit.file)
		old := readFile(t, path)
		changed := strings.ReplaceAll(old, edit.from, edit.to)
		if old == changed {
			t.Fatal("tamper point absent", edit.file, edit.from)
		}
		writeFile(t, path, []byte(changed))
		got := m.bin.RunIn(t, m.dir, m.env, "capture", "--plan", "approved/plan.json", "--expected-plan-hash", m.plan.PlanHash, "--freeze-evidence", "freeze.json", "--out", "bad.json")
		m.safe(t, got.Stdout+got.Stderr)
		if got.Code != 7 && !(edit.file == "review.json" && got.Code == 2) {
			t.Fatal("tampered capture exit", edit.file, got.Code)
		}
		writeFile(t, path, []byte(old))
		if _, err := os.Stat(m.file("bad.json")); !os.IsNotExist(err) {
			t.Fatal("tampered capture published")
		}
	}
	m.yaml = strings.Replace(m.yaml, "level: full", "level: sampled", 1)
	if draft := m.crossPlan(t, "sampled"); draft.Executable || !slices.Contains(draft.Blockers, "unsupported_route_policy") {
		t.Fatal("unexpected verification policy", draft.Blockers)
	}
}
