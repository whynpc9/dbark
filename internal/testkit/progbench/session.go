package progbench

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/disposition"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/review"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// BuildTagged disables Go's VCS stamping. Record the checkout identity
// explicitly alongside the actual executable hash and runtime protocols.
type Build struct {
	Revision   string         `json:"revision"`
	Modified   bool           `json:"modified"`
	BinaryHash string         `json:"dbark_sha256"`
	Version    string         `json:"cli_version"`
	Go         string         `json:"go_version"`
	Platform   string         `json:"platform"`
	Adapters   []string       `json:"adapters"`
	Protocols  map[string]int `json:"protocols"`
	Lint       string         `json:"lint_rules"`
	Comparison string         `json:"comparison_rules"`
}

type Endpoint struct {
	ProfileID string         `json:"profile_id"`
	Product   string         `json:"product_version"`
	Mode      string         `json:"mode"`
	Driver    profile.Driver `json:"driver"`
}

type Session struct {
	FormatVersion int      `json:"format_version"`
	Route         string   `json:"route"`
	CorpusVersion int      `json:"corpus_version"`
	CorpusHash    string   `json:"corpus_sha256"`
	InputHash     string   `json:"input_sha256"`
	SkillsHash    string   `json:"skills_sha256"`
	Release       string   `json:"release_version"`
	Build         Build    `json:"build"`
	Source        Endpoint `json:"source"`
	Target        Endpoint `json:"target"`
}

func ReadEndpoint(file string) (Endpoint, error) {
	p, err := profile.Read(file)
	if err != nil || p.Profile.ID == "" {
		return Endpoint{}, artifact.ErrInvalid
	}
	env := p.Profile.Environment
	return Endpoint{p.Profile.ID, env.ProductVersion, env.Mode, env.Driver}, nil
}

func protocols() map[string]int {
	return map[string]int{
		"prog_workspace": workspace.FormatVersion, "prog_context": progctx.FormatVersion,
		"prog_lint": lint.ReportVersion, "prog_compile": sandbox.CompileVersion, "prog_sandbox": sandbox.RegistryVersion,
		"prog_scalar_case": difftest.ScalarCaseVersion, "prog_procedure_case": difftest.ProcedureCaseVersion,
		"prog_trigger_case": difftest.TriggerCaseVersion,
		"prog_test":         difftest.ReportVersion, "prog_difftest_rules": difftest.RulesVersion,
		"prog_disposition": disposition.FormatVersion, "prog_difference_catalog": disposition.CatalogVersion,
		"prog_review": review.DocumentVersion,
	}
}

func ReadBuild(root, executable, adapter, versionJSON string) (Build, error) {
	var v struct {
		Status, Version string
		Build           struct {
			Go       string `json:"go_version"`
			OS, Arch string
		}
		Adapters  []string
		Protocols map[string]int
	}
	dialect, ok := lint.For(adapter)
	if !ok || json.Unmarshal([]byte(versionJSON), &v) != nil || v.Status != "version" || v.Version == "" ||
		!slices.Contains(v.Adapters, adapter) || v.Build.Go == "" || v.Build.OS == "" || v.Build.Arch == "" {
		return Build{}, artifact.ErrInvalid
	}
	for name, version := range protocols() {
		if v.Protocols[name] != version {
			return Build{}, artifact.ErrInvalid
		}
	}
	sha, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	revision := strings.TrimSpace(string(sha))
	if err != nil || !regexp.MustCompile("^[0-9a-f]{40}$").MatchString(revision) {
		return Build{}, artifact.ErrInvalid
	}
	status, err := exec.Command("git", "-C", root, "status", "--porcelain").Output()
	if err != nil {
		return Build{}, artifact.ErrInvalid
	}
	b, err := os.ReadFile(executable)
	if err != nil {
		return Build{}, artifact.ErrInvalid
	}
	return Build{Revision: revision, Modified: len(status) != 0, BinaryHash: artifact.SHA256(b), Version: v.Version,
		Go: v.Build.Go, Platform: v.Build.OS + "/" + v.Build.Arch, Adapters: v.Adapters, Protocols: v.Protocols,
		Lint: dialect.Rules, Comparison: difftest.Rules}, nil
}

// Prepare never populates submissions or the observer record. The private
// parent stays with the coordinator. Only input/ leaves this environment.
func (s Session) Prepare(dir string, input Files) error {
	if input.Hash() != s.InputHash || s.Build.Modified {
		return artifact.ErrInvalid
	}
	if err := Export(dir, Files{}); err != nil {
		return err
	}
	if err := Export(filepath.Join(dir, "input"), input); err != nil {
		return err
	}
	if err := Export(filepath.Join(dir, "submissions"), Files{}); err != nil {
		return err
	}
	if err := Save(filepath.Join(dir, "session.json"), s); err != nil {
		return err
	}
	return s.Check(dir)
}

// Check both the immutable handoff and the independently reconstructed
// challenge. New fixtures must reproduce the same identities and contexts.
func (s Session) Check(dir string) error {
	b, err := artifact.ReadPrivate(dir, "session.json", maxFile)
	var prior Session
	if err != nil || artifact.Decode(b, &prior) != nil || !reflect.DeepEqual(s, prior) || s.Build.Modified {
		return artifact.ErrInvalid
	}
	input, err := ReadDrop(filepath.Join(dir, "input"))
	if err != nil || input.Hash() != s.InputHash {
		return artifact.ErrInvalid
	}
	if _, err := os.Lstat(filepath.Join(dir, "score.json")); !os.IsNotExist(err) {
		return artifact.ErrInvalid
	}
	return nil
}
