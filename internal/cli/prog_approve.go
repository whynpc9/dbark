package cli

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/readonly"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

func progApprove(c *progCall) int {
	path := c.flags.String("config", "migration.yaml", "trusted configuration for rechecking the cases")
	name := c.flags.String("approver", "", "approver identity")
	keyFile := c.flags.String("signing-key", "", "absolute path of the private signing seed")
	expected := c.flags.String("expected-review-hash", "", "independently reviewed digest")
	production := c.flags.Bool("production-readonly", false, "replay an approved production read-only test on its original source")
	if !c.parse(1, 1) || c.claim != "" || *path == "" || !review.Name(*name) || (*keyFile != "" || *expected != "") && !review.Digest(*expected) {
		return c.misuse()
	}
	prompt, ok := c.stderr.(*os.File)
	if *keyFile == "" && (!ok || c.stdin == nil || !term.IsTerminal(c.stdin.Fd()) || !term.IsTerminal(prompt.Fd())) {
		fmt.Fprintln(c.stderr, "approval needs a terminal or a restricted signing key and the reviewed digest")
		return Usage
	}
	if *keyFile == "" {
		// Never hold a queue, object or sandbox lock while waiting for a
		// person. Reopen and check this exact review under the replay locks.
		s, shown, code := c.approvalInput(*expected, *production)
		if code != OK {
			return code
		}
		s.Close()
		c.locks.Release(locks.Root)
		if !c.confirmReview(prompt, shown) {
			return Usage
		}
		*expected = shown.ReviewHash
	}
	if err := c.lock(locks.Sandbox, locks.Exclusive); err != nil {
		return c.fail(err, Unsafe)
	}
	s, d, code := c.approvalInput(*expected, *production)
	if code != OK {
		return code
	}
	defer s.Close()
	var cfg config.Config
	var err error
	if d.Test.SourceSide == difftest.ProductionReadonly {
		cfg, err = config.LoadReadonlyTests(*path, true)
		if err != nil {
			return c.refuseReadonly(err)
		}
	} else {
		cfg, err = config.LoadTests(*path)
	}
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return Usage
	}
	if cfg.Target.Namespace != d.Namespace || cfg.Target.Kind != d.Context.Platform.Kind {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}

	method := review.Signed
	var key ed25519.PrivateKey
	if *keyFile != "" {
		key, err = review.ReadKey(*keyFile, s.root.FS())
	} else {
		method = review.Interactive
		key, err = review.TerminalKey(cfg.Security.EncryptionKeyEnv, s.root.RunID)
	}
	if err != nil {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	defer clear(key)
	if code := c.replay(s, cfg, d); code != OK {
		return code
	}
	// The person and the test run can both take time. Re-open the exact
	// reviewed inputs before issuing a signature; never sign new file bytes.
	if err := s.refresh(); err != nil {
		return c.fail(err, Unsafe)
	}
	now, err := s.reviewed()
	if err != nil || now.ReviewHash != d.ReviewHash {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	r, err := review.Sign(d.Binding, *name, method, key)
	if err == nil {
		err = s.space.Record("approve", true, s.inputs, r)
	}
	if err != nil {
		return c.fail(err, Unsafe)
	}
	return c.emit(struct {
		stateResult
		Hash   string `json:"review_hash"`
		Signer string `json:"signer_sha256"`
		Method string `json:"method"`
		File   string `json:"approval_file"`
	}{s.state("approved"), d.ReviewHash, r.SignerID(), method, workspace.ResultFile("approve")},
		fmt.Sprintf("approved %s, signer %s", s.space.StableID, r.SignerID()), OK)
}

func (c *progCall) approvalInput(expected string, production bool) (*subject, review.Document, int) {
	s, err := c.open(c.objects[0])
	if err != nil {
		if production {
			return nil, review.Document{}, c.refuseReadonly(err)
		}
		return nil, review.Document{}, c.fail(err, Unsafe)
	}
	// The flag consents to replaying an already reviewed route. It may
	// never choose a different route. Check before the prompt and again
	// after reacquiring the locks, before looking up any credentials.
	tested := s.space.Evidence["test"].Inputs
	wasProduction := tested[workspace.InSourceSide] == difftest.ProductionReadonly
	if production != wasProduction || production && (tested[workspace.InReadonlyApproval] == "" || tested[workspace.InReadonlyApproval] != s.inputs[workspace.InReadonlyApproval]) {
		s.Close()
		return nil, review.Document{}, c.refuseReadonly(readonly.ErrApproval)
	}
	if s.space.State != workspace.Tested {
		s.Close()
		fmt.Fprintln(c.stderr, "only a tested object awaiting approval can be approved")
		return nil, review.Document{}, Blocked
	}
	d, err := s.reviewed()
	if err != nil || expected != "" && expected != d.ReviewHash || d.Test == nil || (d.Test.SourceSide == difftest.ProductionReadonly) != production {
		s.Close()
		return nil, review.Document{}, c.fail(artifact.ErrInvalid, Unsafe)
	}
	return s, d, OK
}

// The reviewed digest identifies every assertion including the waivers.
// Confirm each gap independently without echoing untrusted notes or values.
func (c *progCall) confirmReview(prompt *os.File, d review.Document) bool {
	b := bufio.NewReader(c.stdin)
	ask := func(message, want string) bool {
		fmt.Fprint(prompt, message)
		line, err := b.ReadString('\n')
		if err != nil || strings.TrimRight(line, "\r\n") != want {
			fmt.Fprintln(prompt, "not confirmed, nothing approved")
			return false
		}
		return true
	}
	fmt.Fprintf(prompt, "Approve %q for %q.%q, strategy %s, %d cases, declared coverage only.\n",
		d.Name, d.Namespace, d.Context.Target.Name, d.Disposition.Strategy, len(d.Test.Cases))
	fmt.Fprintf(prompt, "Replaying on %s\n", d.Test.SourceSide)
	if d.Test.ReadonlyApproval != "" {
		fmt.Fprintf(prompt, "Read-only approval %s\n", d.Test.ReadonlyApproval)
	}
	if d.Safety.Sensitive {
		fmt.Fprintln(prompt, "Sensitive workspace. Check the separate approval for real samples.")
	}
	if d.Safety.SecretScan.ReviewRequired || d.Safety.TargetScan.ReviewRequired {
		fmt.Fprintln(prompt, "Possible credentials were flagged. Inspect the original files in the private workspace before approving.")
	}
	for _, id := range d.Uncovered {
		if !ask(fmt.Sprintf("No case covers %q. Type this branch id to accept: ", id), id) {
			return false
		}
	}
	for _, k := range d.Test.Cases {
		for _, field := range k.Masked {
			if !ask(fmt.Sprintf("Case %q does not compare %q. Type the case name to accept: ", k.Name, field), k.Name) {
				return false
			}
		}
	}
	return ask("Type the exact qualified source name to approve: ", d.Name) &&
		ask("Type the full review hash from the reviewed document: ", d.ReviewHash)
}

// Re-run the trusted engine against the exact reviewed pair. An edited
// report and its unkeyed manifest cannot manufacture a passing result.
func (c *progCall) replay(s *subject, cfg config.Config, d review.Document) int {
	t, err := c.trial(s, cfg.Programs.Sandbox.Namespace, true)
	if err != nil {
		return c.fail(err, Unsafe)
	}
	suite, waivers, err := s.suite(t.contract)
	if err != nil || len(suite.Findings) != 0 || len(suite.Cases) == 0 {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	switch d.Test.SourceSide {
	case difftest.ProductionReadonly:
		if !review.Digest(d.Test.ReadonlyApproval) || len(t.contract.Tables) != 0 || cfg.Programs.Twin != nil {
			return c.refuseReadonly(readonly.ErrApproval)
		}
		t.production, err = s.openReadonly(cfg, d.Test.ReadonlyApproval)
		if err != nil {
			return c.refuseReadonly(err)
		}
		defer t.production.Close()
	case difftest.SourceTwin:
		if s.twin == nil || cfg.Programs.Twin == nil || d.Test.ReadonlyApproval != "" {
			return c.fail(artifact.ErrInvalid, Unsafe)
		}
	default:
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	ctx, cancel := context.WithTimeout(c.ctx, testTimeout)
	defer cancel()
	box, code := c.openSandbox(ctx, cfg, s.root)
	if code != OK {
		return code
	}
	defer box.Close()
	r, err := c.execute(ctx, s, t, cfg, box, suite, waivers)
	if err != nil {
		return c.fail(err, Blocked)
	}
	if r.SourceSide != d.Test.SourceSide || r.ReadonlyApproval != d.Test.ReadonlyApproval {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	if !r.Passed() || r.ResultHash != d.Binding.TestResultHash || r.SuiteHash != d.Binding.TestSuiteHash {
		r.Inputs = s.inputs
		if err := s.space.Record("test", r.Passed(), s.inputs, r); err != nil {
			return c.fail(err, Unsafe)
		}
		fmt.Fprintln(c.stderr, "the repeated test differs from the review. Review the new result")
		return VerifyFailed
	}
	o := s.registry.Objects[s.space.StableID]
	read, err := box.Readback(ctx, sandbox.Physical{Name: o.Name, Kind: o.Kind, ID: o.PhysicalID, Valid: true}, string(s.target))
	if err != nil {
		return c.fail(err, Blocked)
	}
	if !sandbox.SameReadback(*d.Compile.Readback, read) {
		return c.fail(artifact.ErrInvalid, Unsafe)
	}
	return OK
}
