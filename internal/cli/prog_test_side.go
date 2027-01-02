package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/twin"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

type diagnosedLine struct {
	Name     string `json:"name"`
	Outcome  string `json:"outcome,omitempty"`
	Category string `json:"category,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// diagnosisResult has neither a verdict nor a result hash. Status is never
// one of a full test, and State is what the object had before.
type diagnosisResult struct {
	stateResult
	Diagnostic       bool                       `json:"diagnostic_only"`
	Side             string                     `json:"side"`
	Basis            string                     `json:"coverage_basis"`
	Coverage         string                     `json:"coverage"`
	Uncovered        []string                   `json:"uncovered_branches"`
	Defaults         []difftest.DefaultCoverage `json:"defaults"`
	Cases            []diagnosedLine            `json:"cases"`
	Findings         []lint.Finding             `json:"findings"`
	SuiteHash        string                     `json:"test_suite_hash"`
	Report           string                     `json:"result_file"`
	SourceSide       string                     `json:"source_side,omitempty"`
	ReadonlyApproval string                     `json:"readonly_approval_hash,omitempty"`
}

// diagnose runs one side with all of its own checks. It records no evidence,
// so the object keeps its state and the report of its last full test.
func (c *progCall) diagnose(s *subject, t trial, cfg config.Config, suite difftest.Suite, side string) int {
	var d difftest.Diagnosis
	var err error
	if len(suite.Findings) > 0 {
		d, err = t.contract.Diagnose(c.ctx, suite, side, nil)
	} else {
		ctx, cancel := context.WithTimeout(c.ctx, testTimeout)
		defer cancel()
		if side == difftest.SourceOnly {
			d, err = c.diagnoseSource(ctx, s, t, cfg, suite)
		} else {
			box, code := c.openSandbox(ctx, cfg, s.root)
			if code != OK {
				return code
			}
			defer box.Close()
			d, err = c.diagnoseTarget(ctx, s, t, box, suite)
		}
	}
	if err != nil {
		return c.fail(err, Blocked)
	}
	if err := s.space.Diagnose(side, d); err != nil {
		return c.fail(err, Unsafe)
	}
	if err := s.refresh(); err != nil {
		return c.fail(err, Unsafe)
	}
	v := diagnosisResult{s.state(d.Status), true, side, d.Coverage.Basis, d.Coverage.Status, d.Coverage.Uncovered, d.Coverage.Defaults, []diagnosedLine{}, d.Findings,
		d.SuiteHash, workspace.DiagnosisFile(side), d.SourceSide, d.ReadonlyApproval}
	var b strings.Builder
	fmt.Fprintf(&b, "diagnosis, %s side only\n", side)
	if d.SourceSide != "" {
		fmt.Fprintf(&b, "source side %s\n", d.SourceSide)
	}
	if d.ReadonlyApproval != "" {
		fmt.Fprintf(&b, "read-only approval %s\n", d.ReadonlyApproval)
	}
	for _, k := range d.Cases {
		v.Cases = append(v.Cases, diagnosedLine{k.Name, k.Outcome, k.Category, k.Reason})
		if k.Reason != "" {
			fmt.Fprintf(&b, "%s: nothing observed, %s\n", k.Name, k.Reason)
		} else {
			fmt.Fprintf(&b, "%s: %s\n", k.Name, strings.TrimSpace(k.Outcome+" "+k.Category))
		}
	}
	b.WriteString(findingText(d.Findings))
	fmt.Fprintf(&b, "%d branch(es) without a declaring case\n", len(d.Coverage.Uncovered))
	fmt.Fprintf(&b, "%s. Nothing was compared, and the object stays %s. Only a run with both sides counts as a test", d.Status, s.space.State)
	code := OK
	if !d.Complete() {
		code = VerifyFailed
	}
	return c.emit(v, b.String(), code)
}

func (c *progCall) diagnoseSource(ctx context.Context, s *subject, t trial, cfg config.Config, suite difftest.Suite) (difftest.Diagnosis, error) {
	if t.production != nil {
		fmt.Fprintln(c.stderr, "checking the approved read-only source")
		return t.contract.Diagnose(ctx, suite, difftest.SourceOnly, t.production)
	}
	fmt.Fprintln(c.stderr, "checking the source twin")
	side, err := twin.Open(ctx, s.root, *s.twin, *cfg.Programs.Twin, t.contract, t.expected)
	if err != nil {
		return difftest.Diagnosis{}, err
	}
	defer side.Close()
	return t.contract.Diagnose(ctx, suite, difftest.SourceOnly, side)
}

func (c *progCall) diagnoseTarget(ctx context.Context, s *subject, t trial, box sandbox.Target, suite difftest.Suite) (d difftest.Diagnosis, err error) {
	runner, ok := box.(trialRunner)
	if !ok {
		return d, artifact.ErrInvalid
	}
	fmt.Fprintln(c.stderr, "checking the sandbox")
	if err := s.registry.Verify(ctx, box, t.job); err != nil {
		return d, err
	}
	if d, err = t.contract.Diagnose(ctx, suite, difftest.TargetOnly, runner.Trial(t.contract)); err != nil {
		return d, err
	}
	return d, s.registry.Verify(ctx, box, t.job)
}
