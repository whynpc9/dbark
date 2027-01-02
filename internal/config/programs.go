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
	Twin    *Twin          `yaml:"twin"`
}

// Twin is a source instance for tests, with a login that may change its
// data. It must never be the production source.
type Twin struct {
	Credential `yaml:",inline"`
	CAFile     string `yaml:"ca_file"`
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
	c, err := LoadTests(path)
	if err != nil && !errors.Is(err, errTwin) {
		return Config{}, err
	}
	c.Programs.Twin = nil
	return c, nil
}

var errTwin = errors.New("programs.twin is missing. The default test route requires a source twin")

// LoadTests keeps the two accounts that may run code: the sandbox and the
// source twin. The production source stays out of reach.
func LoadTests(path string) (Config, error) {
	c, err := load(path, sandbox)
	if err == nil && c.Programs == nil {
		err = errPrograms
	}
	if err != nil {
		return Config{}, err
	}
	c.Programs.Witness.Credential = Credential{}
	if c.Programs.Twin == nil {
		return c, errTwin
	}
	return c, nil
}

// LoadTwin is for a test on the source side alone. The sandbox account stays
// unknown to it.
func LoadTwin(path string) (Config, error) {
	c, err := load(path, twinOnly)
	if err != nil {
		return Config{}, err
	}
	if c.Programs == nil || c.Programs.Twin == nil {
		return Config{}, errTwin
	}
	return c, nil
}

// LoadReadonlyTests is for the operator's explicit production route only.
// Leave the source credential unopened until the local approval is verified.
// Neither a twin nor a witness nor the migration account can be used here.
func LoadReadonlyTests(path string, withSandbox bool) (Config, error) {
	mode := programSourceOnly
	if withSandbox {
		mode = programSource
	}
	c, err := load(path, mode)
	if err != nil {
		return Config{}, err
	}
	if c.Programs == nil {
		if withSandbox {
			return Config{}, errPrograms
		}
		return c, nil
	}
	c.Programs.Twin = nil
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

// locate checks the shape of a credential. Only the command that opens the
// account resolves its secret.
func (c *Credential) locate(dir string) error {
	if (c.File == "") == (c.Env == "") || c.Env != "" && !envName.MatchString(c.Env) || strings.Contains(c.File, "://") {
		return errCredential
	}
	if c.File != "" && !filepath.IsAbs(c.File) {
		c.File = filepath.Join(dir, c.File)
	}
	return nil
}

func (p *Programs) validate(dir, target string, secrets access) error {
	if p == nil {
		return nil
	}
	if t := p.Twin; t != nil {
		if err := t.locate(dir); err != nil {
			return err
		}
		if t.CAFile != "" && !filepath.IsAbs(t.CAFile) {
			t.CAFile = filepath.Join(dir, t.CAFile)
		}
	}
	if secrets == twinOnly || secrets == programSourceOnly {
		// Neither target account is required. Still reject malformed or
		// inline credentials if the operator supplied a shared config.
		if p.Sandbox.withhold() != nil || p.Witness.withhold() != nil {
			return errCredential
		}
		return nil
	}
	for _, a := range []*ProgramAccount{&p.Sandbox, &p.Witness} {
		if strings.TrimSpace(a.Namespace) == "" || strings.EqualFold(a.Namespace, target) {
			return errPrograms
		}
		if err := a.locate(dir); err != nil {
			return err
		}
	}
	if p.Sandbox.Table != "" || p.Witness.Table == "" || strings.EqualFold(p.Sandbox.Namespace, p.Witness.Namespace) {
		return errPrograms
	}
	return nil
}
