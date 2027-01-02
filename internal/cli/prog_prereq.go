package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/bundle"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func (c *progCall) bundlePrerequisites(root *workspace.Root, cfg config.Config, trust review.Trust) int {
	p, _, err := c.prerequisites(root, cfg, trust)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	b, err := p.Encode()
	if err == nil {
		err = root.SaveBundle(b)
	}
	if err != nil {
		return c.fail(err, Unsafe)
	}
	return c.emit(struct {
		Status string   `json:"status"`
		File   string   `json:"file"`
		Hash   string   `json:"prereq_hash"`
		Base   string   `json:"base_plan_hash"`
		Count  int      `json:"units"`
		DAG    []string `json:"dag"`
	}{"bundled", workspace.BundleFile, p.Hash, p.BasePlanHash, len(p.Units), p.DAG},
		fmt.Sprintf("%d approved prerequisites, %s, prerequisite hash %s", len(p.Units), workspace.BundleFile, p.Hash), OK)
}

// Both commands derive selection from the bound data contract. Nothing in
// a supplied manifest, including a public key or a name, selects a unit.
func (c *progCall) prerequisites(root *workspace.Root, cfg config.Config, trust review.Trust) (bundle.Prerequisites, map[string][]byte, error) {
	var empty bundle.Prerequisites
	v, target, err := c.bundleInputs(root)
	if err != nil {
		return empty, nil, err
	}
	base := v.builder.plan
	r, err := profile.Read(cfg.Target.ProfileFile)
	if err != nil || base.Prerequisites != nil || !base.MatchesConfig(cfg) || root.ProfileID != r.Profile.ID ||
		len(r.ProgramRestrictions()) != 0 || v.registry.Migration != base.Target.Namespace {
		return empty, nil, artifact.ErrInvalid
	}
	ids, err := base.PrerequisiteIDs()
	if err != nil {
		return empty, nil, err
	}
	spec := bundle.Specification{RunID: root.RunID, BasePlanHash: root.PlanHash, InventoryHash: root.Triage.InventoryHash,
		TriageHash: root.Triage.TriageHash, ProfileHash: root.ProfileID, Namespace: v.registry.Migration, TargetIdentity: target}
	bodies := map[string][]byte{}
	for _, id := range ids {
		s, err := c.openIn(v.builder, id)
		if err != nil {
			fmt.Fprintf(c.stderr, "cannot establish prerequisite workspace for %s\n", id)
			return empty, nil, err
		}
		u, err := s.prerequisite(trust)
		s.Close()
		if err != nil {
			fmt.Fprintf(c.stderr, "prerequisite %s lacks a trusted approval for a supported function\n", id)
			return empty, nil, err
		}
		spec.Units = append(spec.Units, u)
		bodies[id] = s.target
	}
	p, err := bundle.New(spec, trust.KeyEnv)
	if err != nil {
		return empty, nil, err
	}
	return p, bodies, base.CheckPrerequisites(p)
}

// For pre-table deployment the sandbox must confirm every planned callee,
// not merely the absence of unexpected references. Namespace validation
// and the remapped readback hash stay in approvedDocument.
func exactCalls(routines []progctx.Routine, needs []string, actual []sandbox.Dependency) bool {
	if len(routines) != len(needs) || len(actual) != len(needs) {
		return false
	}
	byName := make(map[string]string, len(needs))
	required := make(map[string]bool, len(needs))
	for i, r := range routines {
		byName[r.Name] = r.StableID
		required[needs[i]] = true
	}
	for _, d := range actual {
		id, ok := byName[d.Name]
		if !ok || !required[id] {
			return false
		}
		delete(required, id)
	}
	return len(required) == 0
}

// approvedDocument has already reconstructed Conditions from the actual
// cases and per-item consents, including the separate read-only gate.
// A signed compiled-only waiver is never evidence for a data dependency.
func testedPrerequisite(d review.Document) bool {
	g, t := d.Binding.Conditions(), d.Test
	return d.Context.Target.Kind == inventory.ScalarFunction &&
		g.Valid() && g.Mode == disposition.Tested && t != nil && t.Trigger == nil && t.Passed() &&
		review.Digest(t.ResultHash) && t.ResultHash == d.Binding.TestResultHash &&
		review.Digest(t.SuiteHash) && t.SuiteHash == d.Binding.TestSuiteHash
}

func (s *subject) prerequisite(trust review.Trust) (bundle.Function, error) {
	u, d, err := s.approvedDocument(&trust)
	if err != nil {
		return bundle.Function{}, err
	}
	if !testedPrerequisite(d) || !exactCalls(s.context.Routines, u.Needs, d.Compile.Readback.Dependencies) {
		return bundle.Function{}, artifact.ErrInvalid
	}
	t := s.context.Target
	exact := func(a progctx.Argument) bool { return a.SourceType == "int" && a.Type == "INT" && len(a.Behavior) == 0 }
	if t.Returns == nil || !exact(*t.Returns) || len(s.context.Relations) != 0 || s.dialect.ReadsClock(s.target) {
		return bundle.Function{}, bundle.ErrDependency
	}
	// Test waivers can cover unvisited branches. A clock on any path
	// still precludes using the function in a persisted data contract.
	source, err := s.outline()
	if err != nil {
		return bundle.Function{}, err
	}
	for _, call := range source.Calls {
		if call.Resolution == outline.Builtin && difftest.ReadsClock(call, nil) {
			return bundle.Function{}, bundle.ErrDependency
		}
	}
	for _, a := range t.Parameters {
		if !exact(a) {
			return bundle.Function{}, bundle.ErrDependency
		}
	}
	in := lint.Input{SQL: s.target, Context: s.context, Functions: s.builder.profile.Functions}
	decl, ok := lint.PrerequisiteDeclaration(in)
	if !ok {
		return bundle.Function{}, artifact.ErrInvalid
	}
	return bundle.Function{StableID: u.StableID, Kind: u.Kind, Name: u.Name, Needs: u.Needs,
		TargetSQLHash: u.TargetSQLHash, ReviewHash: u.ReviewHash, ApprovalHash: u.ApprovalHash,
		Signer: u.Signer, Approver: u.Approver, Method: u.Method, ReadbackHash: u.ReadbackHash,
		Conditions: u.Conditions, TestSuiteHash: d.Test.SuiteHash, TestResultHash: d.Test.ResultHash,
		Arity: len(t.Parameters), Deterministic: decl.Deterministic, ForCalculate: decl.ForCalculate}, nil
}

// Authenticate the canonical file in its locked workspace. Reopen every
// approval under this invocation's trust policy, then snapshot only the
// approved bytes. Capture, apply and resume never follow a workspace path.
func planPrerequisites(path, expected string, trust review.Trust, inv catalog.Inventory, cfg config.Config, r profile.Report, stderr io.Writer) (plan.Plan, error) {
	path = strings.TrimPrefix(path, "."+string(filepath.Separator))
	if filepath.Base(path) != workspace.BundleFile || filepath.Clean(path) != path {
		return plan.Plan{}, artifact.ErrInvalid
	}
	c := &progCall{ctx: context.Background(), stderr: stderr, dir: filepath.Dir(path)}
	c.wait = defaultWait
	defer c.unlock()
	root, err := c.openRoot(locks.Exclusive)
	if err != nil {
		return plan.Plan{}, err
	}
	defer root.Close()
	raw, err := root.Bundle()
	if err != nil {
		return plan.Plan{}, err
	}
	trust.KeyEnv = cfg.Security.EncryptionKeyEnv
	b, sql, err := c.prerequisites(root, cfg, trust)
	if err != nil || b.Hash != expected {
		return plan.Plan{}, artifact.ErrInvalid
	}
	want, err := b.Encode()
	if err != nil || !bytes.Equal(want, raw) {
		return plan.Plan{}, artifact.ErrInvalid
	}
	return plan.BuildWithPrerequisites(inv, cfg, r, b, sql)
}
