package cli

import (
	"errors"
	"fmt"
	"reflect"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/value"
	"github.com/whynpc9/dbark/internal/verify"
)

func progDeploy(c *progCall) int {
	var paths runFiles
	paths.flags(c.flags, true)
	expected := c.flags.String("expected-prog-plan-hash", "", "operator-reviewed deployment plan")
	trust := c.signerFlags()
	if !c.parse(0, 0) || c.claim != "" || !review.Digest(*expected) || paths.dir == "" || paths.config == "" || !paths.valid(c.flags) {
		return c.misuse()
	}
	cfg, err := paths.loadConfig(false)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	open := adapters[cfg.Target.Kind].verifier
	if cfg.Target.Kind != "dm8" || open == nil || cfg.Verification.Level != "full" {
		return c.fail(deploy.ErrNotReady, Blocked)
	}
	trust.KeyEnv = cfg.Security.EncryptionKeyEnv

	root, err := c.openRoot(locks.Exclusive)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer root.Close()
	p, err := c.checkedBundle(root, *trust, *expected)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	if p.Namespace != cfg.Target.Namespace {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	builder, err := newContextBuilder(root)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	run, err := load.Read(paths.dir)
	if err != nil {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	b, err := load.ReadBinding(paths.dir)
	if err != nil || b.Identity != run.Identity || p.Validate(b, builder.plan) != nil {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	defer measureResources(cfg.Limits, c.stderr)()
	src, m, code := paths.inputs(c.ctx, c.stderr, cfg, b.Identity)
	if code != OK {
		return code
	}
	defer src.Close()
	dst, err := open(c.ctx, cfg.Target, src.Profile)
	if err != nil {
		return c.fail(err, Blocked)
	}
	defer dst.Close()

	d := &installation{c, builder, p, *trust, run.RunID, map[string]deploy.Receipt{}}
	req := &deploy.Request{Plan: p, Check: d.check, Load: d.load, Started: d.started, Observed: d.observed}
	report, err := verify.Execute(c.ctx, paths.dir, run, cfg, src, m, dst, verify.Options{Deployment: req})
	if err != nil {
		if report.Programmability != nil {
			fmt.Fprintln(c.stderr, "the run is not ready. Inspect verify.json and resume the same deployment")
			if _, e := c.saveProgramReport(root); e != nil {
				return c.fail(errors.Join(err, e), Unsafe)
			}
		}
		if errors.Is(err, verify.ErrMismatch) || errors.Is(err, value.ErrValue) || errors.Is(err, capture.ErrValue) {
			return VerifyFailed
		}
		return c.fail(err, Recoverable)
	}
	if !report.ReadyForCutover || report.Programmability == nil || report.Programmability.PlanHash != p.Hash {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	if err := d.verified(); err != nil {
		return c.fail(err, Unsafe)
	}
	if _, err := c.saveProgramReport(root); err != nil {
		return c.fail(err, Unsafe)
	}
	return c.emit(struct {
		Status       string `json:"status"`
		CompiledOnly int    `json:"compiled_only"`
		RunID        string `json:"run_id"`
		PlanHash     string `json:"prog_plan_hash"`
		Units        int    `json:"units"`
		Ready        bool   `json:"ready_for_cutover"`
		Scope        string `json:"verification_scope"`
	}{string(workspace.VerifiedAfterDeploy), len(report.Programmability.CompiledOnly), run.RunID, p.Hash, len(p.Units), true, deploy.VerificationScope},
		fmt.Sprintf("%d routines deployed, full data verification passed. %d compiled_only (未经差分测试). Behavior verification covers approved cases and declared coverage only", len(p.Units), len(report.Programmability.CompiledOnly)), OK)
}

func (c *progCall) checkedBundle(root *workspace.Root, t review.Trust, hash string) (deploy.Plan, error) {
	raw, err := root.Bundle()
	if err != nil {
		return deploy.Plan{}, err
	}
	p, err := c.assemble(root, t)
	if err != nil {
		return deploy.Plan{}, err
	}
	return p, p.Check(raw, hash)
}

type installation struct {
	*progCall
	builder  *contextBuilder
	plan     deploy.Plan
	trust    review.Trust
	run      string
	receipts map[string]deploy.Receipt
}

// Check the entire plan again at admission and just before publishing
// READY. The object check below repeats immediately before each execution.
func (d *installation) check() error {
	root, err := d.openRoot(locks.Exclusive)
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = d.checkedBundle(root, d.trust, d.plan.Hash)
	return err
}

func (d *installation) openUnit(want deploy.Unit) (*subject, error) {
	s, err := d.openIn(d.builder, want.StableID)
	if err != nil {
		return nil, err
	}
	u, err := s.approvedUnit(&d.trust)
	if err != nil || !reflect.DeepEqual(u, want) {
		s.Close()
		return nil, artifact.ErrInvalid
	}
	return s, nil
}

func (d *installation) load(u deploy.Unit) ([]byte, error) {
	s, err := d.openUnit(u)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	return s.target, nil
}

func (d *installation) started() error {
	for _, u := range d.plan.Units {
		s, err := d.openUnit(u)
		if err != nil {
			return err
		}
		err = s.space.Recheck(s.inputs)
		s.Close()
		if err != nil {
			return err
		}
	}
	_, err := d.saveProgramReport(d.builder.root)
	return err
}

func (d *installation) observed(u deploy.Unit, id int64) error {
	s, err := d.openUnit(u)
	if err != nil {
		return err
	}
	defer s.Close()
	r := deploy.Receipt{FormatVersion: deploy.ReportVersion, RunID: d.run, PlanHash: d.plan.Hash, StableID: u.StableID, ReviewHash: u.ReviewHash, ApprovalHash: u.ApprovalHash, PhysicalID: id}
	d.receipts[u.StableID] = r
	return s.space.Record("deploy", true, s.inputs, r)
}

func (d *installation) verified() error {
	for _, u := range d.plan.Units {
		r, ok := d.receipts[u.StableID]
		if !ok {
			return artifact.ErrInvalid
		}
		s, err := d.openUnit(u)
		if err != nil {
			return err
		}
		var seen deploy.Receipt
		if s.space.Result("deploy", &seen) != nil || seen != r {
			s.Close()
			return artifact.ErrInvalid
		}
		r.Verified = true
		err = s.space.Record("verify", true, s.inputs, r)
		s.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
