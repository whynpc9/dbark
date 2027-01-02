package config

import (
	"errors"
	"path/filepath"
	"strings"
)

// Programs names the accounts of `dbark prog`. Neither is the migration
// account: the sandbox may only hold objects of prog, and the witness is a
// business account whose table the sandbox must fail to reach.
type Programs struct {
	Sandbox ProgramAccount `yaml:"sandbox"`
	Witness ProgramAccount `yaml:"witness"`
}

type ProgramAccount struct {
	Credential `yaml:",inline"`
	Namespace  string `yaml:"namespace"`
	Table      string `yaml:"table"`
}

var errPrograms = errors.New("programs requires a sandbox account and a witness account with a table, in namespaces of their own")

// LoadSandbox is for the commands that an agent runs. It never resolves a
// source, target or witness secret.
func LoadSandbox(path string) (Config, error) {
	c, err := load(path, sandbox)
	if err == nil && c.Programs == nil {
		err = errPrograms
	}
	if err != nil {
		return Config{}, err
	}
	c.Programs.Witness.Credential = Credential{}
	return c, nil
}

// withhold checks the shape of a credential and then forgets it.
func (c *Credential) withhold() error {
	if c.Env != "" && (c.File != "" || !envName.MatchString(c.Env)) || strings.Contains(c.File, "://") {
		return errCredential
	}
	*c = Credential{}
	return nil
}

func (p *Programs) validate(dir, target string) error {
	if p == nil {
		return nil
	}
	for _, a := range []*ProgramAccount{&p.Sandbox, &p.Witness} {
		if strings.TrimSpace(a.Namespace) == "" || strings.EqualFold(a.Namespace, target) {
			return errPrograms
		}
		// Only the command that opens the account resolves its secret.
		if (a.File == "") == (a.Env == "") || a.Env != "" && !envName.MatchString(a.Env) || strings.Contains(a.File, "://") {
			return errCredential
		}
		if a.File != "" && !filepath.IsAbs(a.File) {
			a.File = filepath.Join(dir, a.File)
		}
	}
	if p.Sandbox.Table != "" || p.Witness.Table == "" || strings.EqualFold(p.Sandbox.Namespace, p.Witness.Namespace) {
		return errPrograms
	}
	return nil
}
