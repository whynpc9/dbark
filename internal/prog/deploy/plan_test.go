package deploy

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/bundle"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/review"
)

func digest(s string) string { return artifact.SHA256([]byte(s)) }

func contracts() (Contract, plan.Plan, load.Binding) {
	c := Contract{FormatVersion: PlanVersion, Phase: AfterFull, RunID: "prog", PlanHash: digest("data"), InventoryHash: digest("inventory"),
		TriageHash: digest("triage"), ProfileHash: digest("profile"), TargetIdentity: digest("database"), Namespace: "FINAL"}
	p := plan.Plan{PlanHash: c.PlanHash, Contract: plan.Contract{Source: catalog.Source{Kind: "sqlserver"}, Target: plan.Target{Kind: "dm8", Namespace: c.Namespace, ProfileID: c.ProfileHash}, Executable: true, Verification: config.Verification{Level: "full"}}}
	for _, name := range []string{"caller", "leaf", "other"} {
		id := digest(name)
		p.Objects = append(p.Objects, plan.Entry{Object: catalog.Object{StableID: id, Kind: "sql_scalar_function"}, Decision: plan.Excluded,
			Names: &plan.NameMap{Name: name}, Exclusion: &plan.Exclusion{ObjectID: id, Approval: plan.Approval{Approved: true}}})
		u := Unit{StableID: id, Name: name, Kind: inventory.ScalarFunction,
			Conditions: disposition.Conditions{Mode: disposition.Tested, Catalog: disposition.CatalogVersion, Decisions: []string{}, Differences: []string{}},
			Needs:      []string{}, TargetSQLHash: digest(name + " sql"),
			ReviewHash: digest(name + " review"), ApprovalHash: digest(name + " approval"), Signer: digest("signer"), Approver: "reviewer", Method: review.Signed, ReadbackHash: digest(name + " catalog")}
		c.Units = append(c.Units, u)
		c.Objects = append(c.Objects, Object{StableID: id, Kind: u.Kind, Final: Blocked, Differences: []string{}, Pending: []string{"deployment_pending"}, ReviewHash: u.ReviewHash, Mode: u.Conditions.Mode, CatalogVersion: u.Conditions.Catalog})
	}
	c.Units[0].Needs = []string{digest("other"), digest("leaf")}
	c.Objects = append(c.Objects, Object{StableID: digest("unapproved"), Kind: "procedure", Final: Blocked, Differences: []string{}, Pending: []string{"manual_only"}})
	b := load.Binding{Identity: load.Identity{RunID: "migration", PlanHash: c.PlanHash, ProfileID: c.ProfileHash, DestinationID: load.DestinationID{Namespace: c.Namespace, TargetIdentity: c.TargetIdentity}}}
	b.IdentityHash, _ = artifact.Hash(b.Identity)
	return c, p, b
}

func TestAfterFullCannotReplacePrerequisite(t *testing.T) {
	c, p, _ := contracts()
	p.Prerequisites = &bundle.Prerequisites{Specification: bundle.Specification{Units: []bundle.Function{
		{StableID: digest("taken"), Name: "ＬＥＡＦ"},
	}}}
	if _, err := Build(c, p); !errors.Is(err, ErrConflict) {
		t.Fatal("reserved prerequisite name", err)
	}
	p.Prerequisites.Units[0].Name = "unused"
	if _, err := Build(c, p); err != nil {
		t.Fatal("disjoint deployment", err)
	}
}

func TestCanonicalDAGAndChecklist(t *testing.T) {
	c, p, b := contracts()
	got, err := Build(c, p)
	if err != nil || got.Validate(b, p) != nil {
		t.Fatal(err)
	}
	slices.Reverse(c.Units[0].Needs)
	slices.Reverse(c.Objects)
	slices.Reverse(c.Units)
	again, err := Build(c, p)
	if err != nil || again.Hash != got.Hash || got.DAG[0] >= got.DAG[1] || got.Ordered()[2].Name != "caller" {
		t.Fatal("unstable dependency order")
	}
	raw, err := got.Encode()
	if err != nil || got.Check(raw, got.Hash) != nil {
		t.Fatal("encoded plan is not admissible")
	}
	for _, bad := range [][]byte{
		bytes.Replace(raw, []byte("caller"), []byte("different"), 1),
		bytes.Replace(raw, []byte(got.Hash), []byte(digest("replacement")), 1),
		bytes.Replace(raw, []byte(`"dag":`), []byte(`"ignore":true,"dag":`), 1),
		bytes.Replace(raw, []byte(`"format_version":`), []byte(`"format_version":1,"format_version":`), 1),
		bytes.Replace(raw, []byte(`"depends_on": []`), []byte(`"depends_on": null`), 1),
	} {
		if got.Check(bad, got.Hash) == nil {
			t.Fatal("altered plan accepted")
		}
	}
	if got.Check(raw, digest("wrong operator approval")) == nil {
		t.Fatal("operator digest ignored")
	}
	for _, o := range got.Checklist(true).Objects {
		if o.StableID == digest("unapproved") {
			if o.Final != Blocked || len(o.Pending) != 1 {
				t.Fatal("unapproved object promoted")
			}
		} else if o.Final != Verified || len(o.Pending) != 0 {
			t.Fatal("expected verified")
		}
	}
	for _, o := range got.Checklist(false).Objects {
		if o.Final != Blocked || len(o.Pending) == 0 {
			t.Fatal("incomplete verification promoted")
		}
	}
}

func TestRefuseUnsafeBundles(t *testing.T) {
	for name, change := range map[string]func(*Contract, *plan.Plan){
		"empty":             func(c *Contract, _ *plan.Plan) { c.Units = nil },
		"data plan blocked": func(_ *Contract, p *plan.Plan) { p.Executable = false },
		"sampled":           func(_ *Contract, p *plan.Plan) { p.Verification.Level = "sampled" },
		"wrong namespace":   func(c *Contract, _ *plan.Plan) { c.Namespace = "OTHER" },
		"foreign kind":      func(c *Contract, _ *plan.Plan) { c.Units[0].Kind = "procedure" },
		"overridden name":   func(c *Contract, _ *plan.Plan) { c.Units[0].Name = "another" },
		"system table":      func(c *Contract, p *plan.Plan) { c.Units[0].Name = "dDl_STEPS"; p.Objects[0].Names.Name = "dDl_STEPS" },
		"collision": func(c *Contract, p *plan.Plan) {
			c.Units[1].Name = "ＣＡＬＬＥＲ"
			p.Objects[1].Names.Name = "ＣＡＬＬＥＲ"
		},
		"data collision": func(_ *Contract, p *plan.Plan) {
			p.Objects = append(p.Objects, plan.Entry{Decision: plan.Auto, Names: &plan.NameMap{Name: "CALLER"}})
		},
		"unapproved exclusion": func(_ *Contract, p *plan.Plan) { p.Objects[1].Exclusion.Approved = false },
		"unapproved caller":    func(c *Contract, _ *plan.Plan) { c.Objects[0].ReviewHash = "" },
		"caller missing":       func(c *Contract, _ *plan.Plan) { c.Objects = c.Objects[1:] },
		"unsigned":             func(c *Contract, _ *plan.Plan) { c.Units[0].Signer = "" },
		"unknown difference":   func(c *Contract, _ *plan.Plan) { c.Objects[0].Differences = []string{"novel"} },
		"missing prerequisite": func(c *Contract, _ *plan.Plan) { c.Units[0].Needs = []string{digest("none")} },
		"duplicate dependency": func(c *Contract, _ *plan.Plan) { c.Units[0].Needs = []string{digest("leaf"), digest("leaf")} },
		"cycle":                func(c *Contract, _ *plan.Plan) { c.Units[1].Needs = []string{digest("caller")} },
		"self":                 func(c *Contract, _ *plan.Plan) { c.Units[1].Needs = []string{digest("leaf")} },
	} {
		t.Run(name, func(t *testing.T) {
			c, p, _ := contracts()
			change(&c, &p)
			if _, err := Build(c, p); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestEncryptedRunEvidence(t *testing.T) {
	c, base, b := contracts()
	p, err := Build(c, base)
	if err != nil {
		t.Fatal(err)
	}
	proof := &Proof{ProofVersion, b.IdentityHash, p, map[string]Statement{}}
	for _, id := range p.DAG {
		proof.Statements[id] = Statement{digest(id + "mark"), digest(id + "source")}
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const env = "DBARK_TEST_PROOF"
	key := make([]byte, 32)
	rand.Read(key)
	t.Setenv(env, base64.StdEncoding.EncodeToString(key))
	if got, err := Read(dir, env, b, base); err != nil || got != nil {
		t.Fatal("data-only run", err)
	}
	if err := proof.Store(dir, env, b, base); err != nil {
		t.Fatal(err)
	}
	if err := proof.Store(dir, env, b, base); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal("proof overwritten")
	}
	restored, err := Read(dir, env, b, base)
	if err != nil || restored.Plan.Hash != p.Hash {
		t.Fatal("missing evidence", err)
	}
	h, _ := restored.StepHash(p.DAG[0])
	other, _ := restored.StepHash(p.DAG[1])
	if h == other || !review.Digest(h) {
		t.Fatal("ambiguous receipt hash")
	}
	foreign := b
	foreign.IdentityHash = digest("another run")
	if _, err := Read(dir, env, foreign, base); err == nil {
		t.Fatal("unbound evidence")
	}
	foreign = b
	foreign.TargetIdentity = digest("another database")
	if _, err := Read(dir, env, foreign, base); err == nil {
		t.Fatal("wrong destination")
	}
	t.Setenv("DBARK_TEST_OTHER_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if _, err := Read(dir, "DBARK_TEST_OTHER_KEY", b, base); err == nil {
		t.Fatal("wrong key")
	}
	path := filepath.Join(dir, ProofFile)
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "caller") || strings.Contains(string(data), proof.Statements[p.DAG[0]].Mark) {
		t.Fatal("cleartext proof")
	}
	data[len(data)-1] ^= 1
	if os.WriteFile(path, data, 0600) != nil {
		t.Fatal("fixture")
	}
	if _, err := Read(dir, env, b, base); err == nil {
		t.Fatal("corruption accepted")
	}
}

func TestProcedureChecklistNeedsAConsistentVerificationMode(t *testing.T) {
	mixed := func() (Contract, plan.Plan) {
		c, p, _ := contracts()
		p.Objects[0].Kind, c.Units[0].Kind, c.Objects[0].Kind = "sql_stored_procedure", inventory.Procedure, inventory.Procedure
		u, o := &c.Units[0], &c.Objects[0]
		u.Conditions.Mode, u.Conditions.Warning = disposition.CompiledOnly, disposition.Untested
		u.Conditions.Decisions = []string{digest("consent")}
		o.Mode, o.Warning = u.Conditions.Mode, u.Conditions.Warning
		u, o = &c.Units[1], &c.Objects[1]
		u.Conditions.Decisions = []string{digest("known")}
		u.Conditions.Differences = []string{disposition.Novel}
		o.Differences = slices.Clone(u.Conditions.Differences)
		return c, p
	}
	c, p := mixed()
	got, err := Build(c, p)
	if err != nil || len(got.Checklist(false).CompiledOnly) != 0 {
		t.Fatal("premature cutover status")
	}
	list := got.Checklist(true)
	if len(list.CompiledOnly) != 1 || list.CompiledOnly[0].Final != disposition.CompiledOnly ||
		list.CompiledOnly[0].Warning != disposition.Untested || list.CompiledOnly[0].StableID != c.Units[0].StableID {
		t.Fatal("separate untested entry missing")
	}
	for _, o := range list.Objects {
		if o.Mode == disposition.CompiledOnly && o.Final == Verified {
			t.Fatal("untested object marked as verified")
		}
	}
	for name, edit := range map[string]func(*Contract){
		"wrong native kind": func(c *Contract) { c.Units[0].Kind = inventory.ScalarFunction },
		"test depends on untested": func(c *Contract) {
			c.Units[0].Needs = []string{}
			c.Units[1].Needs = []string{c.Units[0].StableID}
		},
		"no warning":      func(c *Contract) { c.Units[0].Conditions.Warning, c.Objects[0].Warning = "", "" },
		"wrong mode":      func(c *Contract) { c.Objects[0].Mode = disposition.Tested },
		"no item hash":    func(c *Contract) { c.Units[0].Conditions.Decisions = nil },
		"old catalog":     func(c *Contract) { c.Units[1].Conditions.Catalog--; c.Objects[1].CatalogVersion-- },
		"wrong exception": func(c *Contract) { c.Objects[1].Differences = []string{} },
		"unknown exception": func(c *Contract) {
			c.Units[1].Conditions.Differences = []string{"imaginary"}
			c.Objects[1].Differences = []string{"imaginary"}
		},
		"repeated approval": func(c *Contract) { c.Units[1].Conditions.Decisions = []string{digest("known"), digest("known")} },
		"untested behavior exception": func(c *Contract) {
			c.Units[0].Conditions.Differences, c.Objects[0].Differences = []string{disposition.Novel}, []string{disposition.Novel}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, p := mixed()
			edit(&c)
			if _, err := Build(c, p); err == nil {
				t.Fatal("inconsistent release admitted")
			}
		})
	}
}
