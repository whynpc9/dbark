package bundle

import (
	"bytes"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

func TestPrerequisiteManifest(t *testing.T) {
	const env = "DBARK_TEST_PREREQ"
	t.Setenv(env, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)))
	hash := func(s string) string { return artifact.SHA256([]byte(s)) }
	fn := func(id string, needs ...string) Function {
		return Function{Conditions: disposition.Conditions{Mode: disposition.Tested, Catalog: disposition.CatalogVersion, Decisions: []string{}, Differences: []string{}}, TestSuiteHash: hash("suite"), TestResultHash: hash("result"), StableID: hash(id), Kind: inventory.ScalarFunction, Name: id, Needs: append([]string{}, needs...),
			TargetSQLHash: hash("body" + id), ReviewHash: hash("review" + id), ApprovalHash: hash("approval" + id),
			Signer: hash("key"), Approver: "operator", Method: "ed25519", ReadbackHash: hash("physical" + id), Arity: 1}
	}
	s := Specification{RunID: "prog-run", BasePlanHash: hash("draft"), InventoryHash: hash("inventory"), TriageHash: hash("triage"), ProfileHash: hash("profile"), TargetIdentity: hash("target"), Namespace: "LOAD", Units: []Function{fn("b", hash("a")), fn("a")}}
	b, err := New(s, env)
	if err != nil || b.Authenticate(env) != nil || !slices.Equal(b.DAG, []string{hash("a"), hash("b")}) {
		t.Fatal("unverified schedule", err)
	}
	slices.Reverse(s.Units)
	again, err := New(s, env)
	one, _ := b.Encode()
	two, _ := again.Encode()
	if err != nil || !bytes.Equal(one, two) || strings.Contains(string(one), "bodya") {
		t.Fatal("noncanonical or unredacted bundle")
	}
	for name, edit := range map[string]func(*Prerequisites){
		"decisions":   func(p *Prerequisites) { p.Units[0].Conditions.Decisions = []string{hash("other")} },
		"suite":       func(p *Prerequisites) { p.Units[0].TestSuiteHash = hash("other") },
		"test":        func(p *Prerequisites) { p.Units[0].TestResultHash = hash("other") },
		"run":         func(p *Prerequisites) { p.RunID = "other" },
		"profile":     func(p *Prerequisites) { p.ProfileHash = hash("foreign") },
		"owner":       func(p *Prerequisites) { p.TargetIdentity = hash("other") },
		"order":       func(p *Prerequisites) { slices.Reverse(p.DAG) },
		"signer":      func(p *Prerequisites) { p.Units[0].Signer = hash("other") },
		"approval":    func(p *Prerequisites) { p.Units[0].ApprovalHash = hash("other") },
		"missing":     func(p *Prerequisites) { p.Units = p.Units[:1] },
		"phase":       func(p *Prerequisites) { p.Phase = "after_full" },
		"version":     func(p *Prerequisites) { p.FormatVersion++ },
		"signature":   func(p *Prerequisites) { p.Authentication = hash("other") },
		"arity":       func(p *Prerequisites) { p.Units[0].Arity++ },
		"calculate":   func(p *Prerequisites) { p.Units[0].ForCalculate = true },
		"determinism": func(p *Prerequisites) { p.Units[0].Deterministic = true },
	} {
		t.Run(name, func(t *testing.T) {
			var got Prerequisites
			if artifact.Decode(one, &got) != nil {
				t.Fatal("round trip")
			}
			edit(&got)
			got.Hash, _ = artifact.Hash(got.Specification)
			if got.Authenticate(env) == nil {
				t.Fatal("self-hashed replacement accepted")
			}
		})
	}
	for _, g := range []disposition.Conditions{
		{Catalog: disposition.CatalogVersion, Mode: disposition.CompiledOnly, Warning: disposition.Untested, Decisions: []string{hash("compile")}, Differences: []string{}},
		{Catalog: disposition.CatalogVersion, Mode: disposition.Tested, Decisions: []string{}, Differences: []string{disposition.Novel}},
		{Catalog: disposition.CatalogVersion - 1, Mode: disposition.Tested, Decisions: []string{}, Differences: []string{}},
	} {
		f := fn("a")
		f.Conditions = g
		s.Units = []Function{f}
		if _, err := New(s, env); err == nil {
			t.Fatal("ineligible release conditions accepted", g.Mode)
		}
	}
	caller := fn("b", hash("a"))
	caller.ForCalculate = true
	for _, bad := range [][]Function{nil, {caller, fn("a")}, {fn("a"), fn("a")}, {fn("b", hash("a"))}, {fn("b", hash("a")), fn("a", hash("b"))}, {fn("a", hash("b"), hash("b")), fn("b")}} {
		s.Units = bad
		if _, err := New(s, env); err == nil {
			t.Fatal("invalid closure accepted")
		}
	}
	t.Setenv(env, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32)))
	if b.Authenticate(env) == nil {
		t.Fatal("wrong operator key accepted")
	}
}
