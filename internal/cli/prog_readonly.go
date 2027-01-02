package cli

import (
	"bufio"
	"context"
	"fmt"
	"maps"
	"os"
	"os/user"
	"reflect"
	"strings"

	"github.com/charmbracelet/x/term"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/locks"
	"github.com/whynpc9/dbark/internal/prog/readonly"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// A production refusal never falls back to another side or a weaker gate.
func (c *progCall) refuseReadonly(err error) int {
	if code, ok := c.refused(err); ok {
		return code
	}
	switch err {
	case readonly.ErrImpure, readonly.ErrSuite, readonly.ErrApproval, readonly.ErrProtection:
		fmt.Fprintln(c.stderr, err)
	default:
		fmt.Fprintln(c.stderr, "cannot prove this object's eligibility for production read-only tests")
	}
	return Unsafe
}

func (s *subject) readonlyRequest() (readonly.Request, error) {
	if s.space.Object.Kind != inventory.ScalarFunction && s.space.Object.Kind != inventory.InlineTableFunction ||
		len(s.context.Relations) != 0 || len(s.context.Blockers) != 0 || len(kindBlocker(s.dialect, s.context.Target.Kind)) != 0 || s.oversize {
		return readonly.Request{}, readonly.ErrImpure
	}
	k, err := s.contract()
	if err != nil || k.Procedure != nil || len(k.Tables) != 0 {
		return readonly.Request{}, readonly.ErrImpure
	}
	// No relation may enter this contract, even through another routine.
	suite, _, err := s.suite(k)
	if err != nil {
		return readonly.Request{}, err
	}
	return readonly.Prepare(s.root.RunID, s.root.PlanHash, s.root.Inventory, s.inputs, k, suite)
}

// This check is local. Status, reviews and ordinary twin runs do not need
// credentials or a signing key. Open separately authenticates the signer.
func (s *subject) checkedReadonly() (readonly.Request, []byte, error) {
	r, err := s.readonlyRequest()
	if err != nil {
		return r, nil, err
	}
	data, err := s.space.ReadonlyApproval()
	if err != nil {
		return r, nil, err
	}
	if _, err := r.Check(data); err != nil {
		return r, nil, err
	}
	return r, data, nil
}

// When replaying a reviewed test, require the original decision byte for
// byte. A second valid decision authorizes a new test, never that replay.
func (s *subject) openReadonly(cfg config.Config, expected string) (*readonly.Session, error) {
	r, data, err := s.checkedReadonly()
	if err != nil {
		return nil, err
	}
	if expected != "" && expected != artifact.SHA256(data) {
		return nil, readonly.ErrApproval
	}
	return r.Open(cfg.Source, cfg.Security.EncryptionKeyEnv, data)
}

// Keep the two routes independent. A new approval alone cannot invalidate a
// twin result, nor can replacing the twin invalidate an approved source test.
func (s *subject) testInputs(side, approval string) workspace.Inputs {
	in := maps.Clone(s.inputs)
	delete(in, workspace.InTwin)
	delete(in, workspace.InReadonlyApproval)
	in[workspace.InSourceSide] = side
	if side == difftest.ProductionReadonly {
		in[workspace.InReadonlyApproval] = approval
	} else if s.twin != nil {
		in[workspace.InTwin] = s.twin.Hash
	}
	return in
}

func (s *subject) currentTestInputs() workspace.Inputs {
	if s.space.Evidence["test"].Inputs[workspace.InSourceSide] == difftest.ProductionReadonly {
		var hash string
		if _, data, err := s.checkedReadonly(); err == nil {
			hash = artifact.SHA256(data)
		}
		return s.testInputs(difftest.ProductionReadonly, hash)
	}
	return s.testInputs(difftest.SourceTwin, "")
}

func (s *subject) inspectReadonly(ctx context.Context, cfg config.Config) (readonly.Binding, error) {
	r, err := s.readonlyRequest()
	if err != nil {
		return readonly.Binding{}, err
	}
	return r.Inspect(ctx, cfg.Source, cfg.Security.EncryptionKeyEnv)
}

func progReadonlyApprove(c *progCall) int {
	path := c.flags.String("config", "", "trusted operator configuration")
	approver := c.flags.String("approver", "", "operator name (default: current user)")
	reason := c.flags.String("reason", "run these cases on the read-only production source", "purpose of the test")
	if !c.parse(1, 1) || *path == "" || c.claim != "" || !plainText(*reason) {
		return c.misuse()
	}
	prompt, ok := c.stderr.(*os.File)
	if !ok || c.stdin == nil || !term.IsTerminal(prompt.Fd()) || !term.IsTerminal(c.stdin.Fd()) {
		fmt.Fprintln(c.stderr, "production read-only approval requires a person at an interactive terminal")
		return Unsafe
	}
	if *approver == "" {
		if op, err := user.Current(); err == nil {
			*approver = op.Username
		}
	}
	if !plainText(*approver) || len(*approver) > 128 {
		return c.misuse()
	}
	cfg, err := config.LoadReadonlyTests(*path, false)
	if err != nil {
		return c.refuseReadonly(err)
	}
	s, err := c.open(c.objects[0])
	if err != nil {
		return c.refuseReadonly(err)
	}
	full, database := s.space.QualifiedName, s.root.Inventory.Source.Database
	before, err := s.inspectReadonly(c.ctx, cfg)
	s.Close()
	c.locks.Release(locks.Root)
	if err != nil {
		return c.refuseReadonly(err)
	}
	if !plainText(full) {
		return c.refuseReadonly(readonly.ErrImpure)
	}
	fmt.Fprintf(prompt, "Authorize production_readonly for %q in %q (%s)\n", full, database, before.Kind)
	fmt.Fprintf(prompt, "Instance and principal  %s\nDefinition  %s\nDependency closure  %s\n", before.IdentityHash, before.Definition, before.ClosureHash)
	fmt.Fprintf(prompt, "Suite  %s\nInputs  %s\n%d case(s), %d executions each per run, %d ms per call. No fixtures or deployment.\n", before.SuiteHash, before.InputsHash, before.Cases, before.Repetitions, before.TimeoutMS)
	fmt.Fprintf(prompt, "Operator %q, reason %q\nType READ ONLY followed by the full name to authorize: ", *approver, *reason)
	line, err := bufio.NewReader(c.stdin).ReadString('\n')
	if err != nil || strings.TrimRight(line, "\r\n") != "READ ONLY "+full {
		fmt.Fprintln(prompt, "not confirmed, no authorization recorded")
		return Unsafe
	}

	// No locks held during the prompt. Reopen by id, including the complete
	// live proof and the operator's original choice of trust configuration.
	again, err := config.LoadReadonlyTests(*path, false)
	if err != nil || !reflect.DeepEqual(cfg.Source, again.Source) || cfg.Security.EncryptionKeyEnv != again.Security.EncryptionKeyEnv {
		return c.refuseReadonly(readonly.ErrApproval)
	}
	s, err = c.open(before.StableID)
	if err != nil {
		return c.refuseReadonly(err)
	}
	defer s.Close()
	after, err := s.inspectReadonly(c.ctx, cfg)
	if err != nil || before != after || full != s.space.QualifiedName {
		return c.refuseReadonly(readonly.ErrApproval)
	}
	data, err := after.Confirm(cfg.Security.EncryptionKeyEnv, *approver, *reason)
	if err != nil {
		return c.refuseReadonly(err)
	}
	if err := s.space.AuthorizeReadonly(data); err != nil {
		return c.refuseReadonly(err)
	}
	if err := s.gather(); err != nil {
		return c.refuseReadonly(err)
	}
	hash := artifact.SHA256(data)
	return c.emit(struct {
		stateResult
		SourceSide string `json:"source_side"`
		Approval   string `json:"readonly_approval_hash"`
		File       string `json:"approval_file"`
	}{s.state("readonly_approved"), difftest.ProductionReadonly, hash, workspace.ReadonlyApprovalFile},
		fmt.Sprintf("production_readonly authorized for %s, approval %s", full, hash), OK)
}
