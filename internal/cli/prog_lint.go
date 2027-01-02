package cli

import (
	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

type lintResult struct {
	stateResult
	Findings []lint.Finding `json:"findings"`
	Report   string         `json:"result_file"`
}

func progLint(c *progCall) int {
	if !c.parse(1, 1) {
		return c.misuse()
	}
	s, err := c.open(c.objects[0])
	if err != nil {
		return c.fail(err, Unsafe)
	}
	defer s.Close()
	if code, stop := c.unsupported(s); stop {
		return code
	}
	report, err := s.lint()
	if err != nil {
		return c.fail(err, Unsafe)
	}
	return c.lintResult(s, report)
}

func (c *progCall) lintResult(s *subject, r lint.Report) int {
	code, text := OK, "lint ok"
	if r.Status != "lint_ok" {
		code, text = VerifyFailed, findingText(r.Findings)
	}
	return c.emit(lintResult{s.state(r.Status), r.Findings, workspace.ResultFile("lint")}, text, code)
}

// lint always runs again. It is cheap, and the recorded result then belongs
// to exactly the bytes that the caller holds.
func (s *subject) lint() (lint.Report, error) {
	r, err := s.check()
	if err != nil {
		return r, err
	}
	return r, s.space.Record("lint", r.Status == "lint_ok", s.inputs, r)
}

// check is lint without a record.
func (s *subject) check() (lint.Report, error) {
	r := lint.Report{FormatVersion: lint.ReportVersion, Status: "lint_ok", StableID: s.space.StableID, Rules: s.dialect.Rules, Findings: []lint.Finding{}, Inputs: s.inputs}
	at := func(code, file, hint string) {
		r.Findings = append(r.Findings, lint.Finding{Code: code, File: file, Line: 1, Column: 1, Hint: hint})
	}
	raw, err := s.disposition()
	if err != nil {
		return r, err
	}
	if plan, err := disposition.Parse(raw, s.risks()); err != nil {
		at("invalid_disposition", workspace.DispositionFile, "check strategy, catalog id, impact and exact scope")
	} else if !plan.SQL() {
		at("human_exclusion_required", workspace.DispositionFile, "move_to_app and exclude require prog exclude")
	}
	switch {
	case s.oversize:
		at("file_too_large", workspace.TargetFile, "")
	case s.target == nil:
		at("missing_file", workspace.TargetFile, "write the target SQL first")
	default:
		r.Findings = append(r.Findings, s.dialect.Run(lint.Input{File: workspace.TargetFile, SQL: s.target, Context: s.context, Functions: s.builder.profile.Functions})...)
	}
	if len(r.Findings) > 0 {
		r.Status = "lint_failed"
	}
	return r, nil
}

// disposition returns the same file that the gate digested.
func (s *subject) disposition() ([]byte, error) {
	data, err := s.space.Agent(workspace.DispositionFile)
	h := ""
	if data != nil {
		h = artifact.SHA256(data)
	}
	if err != nil || h != s.inputs[workspace.InDisposition] {
		return nil, artifact.ErrInvalid
	}
	return data, nil
}
