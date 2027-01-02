package cli

import (
	"fmt"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/queue"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/triage"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func (c *progCall) signerFlags() *review.Trust {
	t := &review.Trust{}
	c.flags.Func("trusted-signer", "SHA-256 of a trusted Ed25519 public key, repeatable", func(v string) error {
		if !review.Digest(v) {
			return artifact.ErrInvalid
		}
		t.Signers = append(t.Signers, v)
		return nil
	})
	return t
}

type untestedSummary struct {
	CompiledOnly int    `json:"compiled_only"`
	Warning      string `json:"warning,omitempty"`
}

func summarizeUntested(p deploy.Plan) (untestedSummary, string) {
	var summary untestedSummary
	for _, u := range p.Units {
		if u.Conditions.Mode == disposition.CompiledOnly {
			summary.CompiledOnly++
		}
	}
	if summary.CompiledOnly == 0 {
		return summary, ""
	}
	summary.Warning = disposition.Untested
	return summary, fmt.Sprintf(". %d compiled_only (%s)", summary.CompiledOnly, summary.Warning)
}

func progBundle(c *progCall) int {
	path := c.flags.String("config", "migration.yaml", "operator configuration")
	prereq := c.flags.Bool("prereq", false, "only functions required before table creation")
	trust := c.signerFlags()
	if !c.parse(0, 0) || c.claim != "" || *path == "" {
		return c.misuse()
	}
	cfg, err := config.LoadOffline(*path)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	trust.KeyEnv = cfg.Security.EncryptionKeyEnv
	root, err := c.openRoot(locks.Exclusive)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	if *prereq {
		return c.bundlePrerequisites(root, cfg, *trust)
	}
	p, err := c.assemble(root, *trust)
	if err == nil && (p.Namespace != cfg.Target.Namespace || cfg.Target.Kind != "dm8") {
		err = artifact.ErrInvalid
	}
	if err != nil {
		return c.fail(err, Unsafe)
	}
	raw, err := p.Encode()
	if err == nil {
		err = root.SaveBundle(raw)
	}
	if err != nil {
		return c.fail(err, Unsafe)
	}
	summary, notice := summarizeUntested(p)
	return c.emit(struct {
		untestedSummary
		Status string   `json:"status"`
		File   string   `json:"file"`
		Hash   string   `json:"prog_plan_hash"`
		Plan   string   `json:"plan_hash"`
		Count  int      `json:"units"`
		DAG    []string `json:"dag"`
	}{summary, "bundled", workspace.BundleFile, p.Hash, p.PlanHash, len(p.Units), p.DAG},
		fmt.Sprintf("%d approved units, %s, prog plan hash %s", len(p.Units), workspace.BundleFile, p.Hash)+notice, OK)
}

// Build from the live workspaces on both paths. Never select a subset on
// the authority of the plan file supplied to deploy.
func (c *progCall) bundleInputs(root *workspace.Root) (*survey, string, error) {
	v, err := c.survey(root)
	if err != nil {
		return nil, "", err
	}
	if v.builder == nil {
		return nil, "", workspace.ErrNotBound
	}
	if v.registry == nil {
		return nil, "", sandbox.ErrNotAdmitted
	}
	if !root.Inventory.Complete || len(v.In(queue.Invalid)) != 0 {
		return nil, "", artifact.ErrInvalid
	}
	id := v.registry.Identity
	target, err := artifact.Hash([]string{id.Kind, id.Database, id.Permanent, id.Incarnation})
	return v, target, err
}

func (c *progCall) assemble(root *workspace.Root, trust review.Trust) (deploy.Plan, error) {
	v, target, err := c.bundleInputs(root)
	if err != nil {
		return deploy.Plan{}, err
	}
	contract := deploy.Contract{FormatVersion: deploy.PlanVersion, Phase: deploy.AfterFull, RunID: root.RunID,
		PlanHash: root.PlanHash, InventoryHash: root.Triage.InventoryHash, TriageHash: root.Triage.TriageHash,
		ProfileHash: root.ProfileID, Namespace: v.registry.Migration, TargetIdentity: target}
	for _, item := range root.Triage.Items {
		e := v.Entry(item.StableID)
		o := programObject(item)
		if e.Workspace && (e.Verdict == triage.Eligible || e.Verdict == triage.ManualOnly) && (e.State.Reached(workspace.Approved) || e.State == workspace.Drafting && e.Holder == nil) {
			s, err := c.openIn(v.builder, item.StableID)
			if err != nil {
				return deploy.Plan{}, err
			}
			if s.space.State.Reached(workspace.Approved) {
				u, err := s.approvedUnit(&trust)
				if err != nil {
					s.Close()
					return deploy.Plan{}, err
				}
				o.ReviewHash = u.ReviewHash
				o.Mode, o.Warning, o.CatalogVersion, o.Differences = u.Conditions.Mode, u.Conditions.Warning, u.Conditions.Catalog, u.Conditions.Differences
				o.Pending = []string{"deployment_pending"}
				contract.Units = append(contract.Units, u)
			}
			s.Close()
		}
		contract.Objects = append(contract.Objects, o)
	}
	return deploy.Build(contract, v.builder.plan)
}

func programObject(item triage.Item) deploy.Object {
	o := deploy.Object{StableID: item.StableID, Kind: item.Kind, Final: deploy.Blocked, Differences: []string{}, Pending: []string{"approval_pending"}}
	switch item.Verdict {
	case triage.Excluded:
		o.Pending = []string{}
		o.Final = deploy.Excluded
		if slices.Contains(item.Reasons, "move_to_app") {
			o.Final = deploy.Moved
		}
	case triage.Blocked, triage.ManualOnly:
		o.Pending = []string{string(item.Verdict)}
	}
	return o
}

// An offline status can validate the signature but cannot establish its
// trust anchor. Bundle and deploy always supply the independent allowlist.
func (s *subject) approvedUnit(trust *review.Trust) (deploy.Unit, error) {
	u, _, err := s.approvedDocument(trust)
	return u, err
}

func (s *subject) approvedDocument(trust *review.Trust) (deploy.Unit, review.Document, error) {
	var u deploy.Unit
	var r review.Record
	if !s.space.State.Reached(workspace.Approved) || s.space.Result("approve", &r) != nil {
		return u, review.Document{}, artifact.ErrInvalid
	}
	d, err := s.reviewDocument(false, r.VerificationMode == disposition.CompiledOnly)
	if err != nil || s.releaseable(d) != nil {
		return u, review.Document{}, artifact.ErrInvalid
	}
	if trust == nil {
		err = r.Check(d.Binding)
	} else {
		err = trust.Verify(r, d.Binding)
	}
	if err != nil {
		return u, review.Document{}, err
	}
	original, err := s.originalReview(d, r.Rebuild)
	if err != nil {
		return u, review.Document{}, err
	}
	back := *d.Compile.Readback
	back.Dependencies = slices.Clone(back.Dependencies)
	for i, dep := range back.Dependencies {
		if dep.Namespace != s.registry.Identity.Namespace {
			return u, review.Document{}, artifact.ErrInvalid
		}
		back.Dependencies[i].Namespace = s.registry.Migration
	}
	h, err := sandbox.ReadbackHash(back)
	if err != nil {
		return u, review.Document{}, err
	}
	needs := append([]string{}, s.space.Verdict.Needs...)
	slices.Sort(needs)
	u = deploy.Unit{StableID: r.StableID, Kind: s.space.Kind, Name: d.Context.Target.Name, Needs: needs,
		Conditions:    r.Binding.Conditions(),
		TargetSQLHash: r.TargetSQLHash, ReviewHash: original.ReviewHash, ApprovalHash: s.inputs[workspace.InApproval],
		Signer: r.SignerID(), Approver: r.Approver, Method: r.Method, ReadbackHash: h}
	if d.Test != nil {
		u.Trigger = d.Test.Trigger
	}
	return u, d, nil
}
