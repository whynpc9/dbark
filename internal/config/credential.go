package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Credential struct {
	Env  string `yaml:"dsn_env" json:"-"`
	File string `yaml:"dsn_file" json:"-"`
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var errCredential = errors.New("expected one valid dsn_env or a private, readable dsn_file")

func (c *Credential) validate(dir string) error {
	if c.File == "" {
		if !envName.MatchString(c.Env) {
			return errCredential
		}
		return nil
	}
	if c.Env != "" || strings.Contains(c.File, "://") {
		return errCredential
	}
	if !filepath.IsAbs(c.File) {
		c.File = filepath.Join(dir, c.File)
	}
	_, err := c.Resolve()
	return err
}

// Resolve is for opening connections only. Recheck the file on every read,
// even when validation happened earlier in the same process.
func (c Credential) Resolve() (string, error) {
	if c.File == "" && envName.MatchString(c.Env) {
		if value := os.Getenv(c.Env); strings.TrimSpace(value) != "" {
			return value, nil
		}
		return "", errCredential
	}
	if c.Env != "" || c.File == "" {
		return "", errCredential
	}
	before, err := os.Lstat(c.File)
	if err != nil || !before.Mode().IsRegular() {
		return "", errCredential
	}
	f, err := os.Open(c.File)
	if err != nil {
		return "", errCredential
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || !privateFile(f, info) {
		return "", errCredential
	}
	const maxSize = 64 << 10
	b, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(b) > maxSize {
		return "", errCredential
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\x00\r\n") {
		return "", errCredential
	}
	return value, nil
}
