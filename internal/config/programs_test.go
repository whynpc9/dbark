package config_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/config"
)

const programs = `programs:
  sandbox: {dsn_env: BOX, namespace: BOX}
  witness: {dsn_file: witness, namespace: APP, table: W}
`

func TestProgramAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	c, err := config.Load(write(t, path, minimal+programs))
	if err != nil || c.Programs == nil || c.Programs.Witness.File != filepath.Join(filepath.Dir(path), "witness") {
		t.Fatal(err)
	}
	// The agent's configuration can lack every other secret.
	text := strings.NewReplacer("dsn_env: DBARK_TEST_SOURCE", "dsn_file: missing-source", "dsn_env: DBARK_TEST_TARGET", "dsn_file: missing-target").Replace(minimal)
	c, err = config.LoadSandbox(write(t, path, text+programs))
	none := config.Credential{}
	if err != nil || c.Source.Credential != none || c.Target.Credential != none || c.Programs.Witness.Credential != none || c.Programs.Sandbox.Env != "BOX" {
		t.Fatal("sandbox credentials", err)
	}
	if _, err := config.Load(path); err == nil {
		t.Fatal("other commands lost credential enforcement")
	}
	if _, err := config.LoadSandbox(write(t, path, minimal)); err == nil {
		t.Fatal("no programs section")
	}
	for _, change := range [][2]string{
		{"namespace: BOX", "namespace: FRESH"}, {"namespace: BOX", "namespace: app"}, {"namespace: APP", "namespace: fresh"}, {"namespace: BOX", "namespace: ' '"},
		{", table: W", ""}, {"namespace: BOX", "namespace: BOX, table: X"}, {"dsn_env: BOX, ", ""}, {"dsn_env: BOX", "dsn_env: BOX, dsn_file: x"},
		{"dsn_env: BOX", "dsn_env: 'dm://u:NEVER_LOG@h'"}, {"dsn_file: witness", "dsn_file: 'dm://u:NEVER_LOG@h'"}, {"table: W", "table: W, user: x"},
	} {
		_, err := config.Load(write(t, path, minimal+strings.Replace(programs, change[0], change[1], 1)))
		if err == nil || strings.Contains(err.Error(), "NEVER_LOG") {
			t.Errorf("%v: %v", change, err)
		}
	}
}

func TestTwinAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	none := config.Credential{}
	twin := programs + "  twin: {dsn_file: twin, ca_file: ca.pem}\n"
	c, err := config.Load(write(t, path, minimal+twin))
	if err != nil || c.Programs.Twin == nil || c.Programs.Twin.File != filepath.Join(filepath.Dir(path), "twin") || c.Programs.Twin.CAFile != filepath.Join(filepath.Dir(path), "ca.pem") {
		t.Fatal(err, c.Programs)
	}
	// A test holds the two accounts that run code, and nothing else.
	c, err = config.LoadTests(path)
	if err != nil || c.Source.Credential != none || c.Target.Credential != none || c.Programs.Witness.Credential != none ||
		c.Programs.Twin.Credential == none || c.Programs.Sandbox.Credential == none {
		t.Fatal("test credentials", err)
	}
	if c, err = config.LoadSandbox(path); err != nil || c.Programs.Twin != nil {
		t.Fatal("the sandbox commands hold the twin", err)
	}
	c, err = config.LoadTwin(path)
	if err != nil || c.Source.Credential != none || c.Target.Credential != none || c.Programs.Witness.Credential != none || c.Programs.Sandbox.Credential != none ||
		c.Programs.Twin.Credential == none {
		t.Fatal("source side credentials", err)
	}
	if _, err := config.LoadTwin(write(t, path, minimal+programs)); err == nil {
		t.Fatal("no twin")
	}
	if _, err := config.LoadTests(write(t, path, minimal+programs)); err == nil {
		t.Fatal("no twin")
	}
	for _, bad := range []string{"{ca_file: x}", "{dsn_env: A, dsn_file: b}", "{dsn_env: 'sqlserver://u:NEVER_LOG@h'}", "{dsn_file: 'sqlserver://u:NEVER_LOG@h'}", "{dsn_env: A, namespace: B}"} {
		if _, err := config.Load(write(t, path, minimal+programs+"  twin: "+bad+"\n")); err == nil || strings.Contains(err.Error(), "NEVER_LOG") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestSourceOnlyNeedsJustTheTwin(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	const account = "  twin: {dsn_file: twin, ca_file: ca.pem}\n"
	for _, section := range []string{
		"programs:\n" + account,
		strings.Replace(programs, "dsn_env: BOX, ", "", 1) + account,
	} {
		c, err := config.LoadTwin(write(t, path, minimal+section))
		if err != nil {
			t.Errorf("load twin: %v", err)
			continue
		}
		none := config.Credential{}
		if c.Programs.Twin == nil || c.Programs.Twin.File != filepath.Join(dir, "twin") || c.Programs.Twin.CAFile != filepath.Join(dir, "ca.pem") ||
			c.Source.Credential != none || c.Target.Credential != none || c.Programs.Sandbox.Credential != none || c.Programs.Witness.Credential != none {
			t.Error("source diagnosis did not isolate the twin credential")
		}
		for _, load := range []func(string) (config.Config, error){config.LoadTests, config.LoadSandbox, config.Load} {
			if _, err := load(path); err == nil {
				t.Error("missing sandbox accepted outside source diagnosis")
			}
		}
	}
	for _, bad := range []string{
		"programs:\n  twin: {ca_file: ca.pem}\n",
		"programs:\n  sandbox: {dsn_file: 'dm://u:NEVER_LOG@h'}\n" + account,
		"programs:\n  witness: {dsn_file: x, dsn_env: W}\n" + account,
	} {
		if _, err := config.LoadTwin(write(t, path, minimal+bad)); err == nil || strings.Contains(err.Error(), "NEVER_LOG") {
			t.Errorf("bad credential declaration: %v", err)
		}
	}
}

func TestReadonlyProgramAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	none := config.Credential{}
	text := strings.NewReplacer("dsn_env: DBARK_TEST_SOURCE", "dsn_file: missing-source", "dsn_env: DBARK_TEST_TARGET", "dsn_file: missing-target").Replace(minimal)
	for _, extra := range []string{"", "  twin: {dsn_file: missing-twin}\n"} {
		write(t, path, text+programs+extra)
		for _, both := range []bool{false, true} {
			c, err := config.LoadReadonlyTests(path, both)
			if err != nil || c.Source.File != filepath.Join(filepath.Dir(path), "missing-source") || c.Target.Credential != none ||
				c.Programs.Witness.Credential != none || c.Programs.Twin != nil || (c.Programs.Sandbox.Env == "BOX") != both {
				t.Fatal("wrong credential boundary", err)
			}
		}
		c, err := config.LoadTests(path)
		if c.Source.Credential != none || (err == nil) != (extra != "") {
			t.Fatal("normal test route exposed production or lost its twin requirement")
		}
	}
	thin := strings.Replace(text, "dsn_file: missing-target, ", "", 1)
	for _, section := range []string{"", "programs: {}\n", "programs:\n  twin: {dsn_file: unused}\n", "programs:\n  sandbox: {namespace: BOX}\n"} {
		c, err := config.LoadReadonlyTests(write(t, path, thin+section), false)
		if err != nil || c.Source.File != filepath.Join(filepath.Dir(path), "missing-source") || c.Target.Credential != none ||
			c.Programs != nil && (c.Programs.Twin != nil || c.Programs.Sandbox.Credential != none || c.Programs.Witness.Credential != none) {
			t.Fatal("production diagnosis required a target account", err)
		}
		if _, err := config.LoadReadonlyTests(path, true); err == nil {
			t.Fatal("production comparison without sandbox")
		}
	}
	for _, bad := range []string{
		"sandbox: {dsn_file: 'dm://u:NEVER_LOG@h'}", "witness: {dsn_file: x, dsn_env: W}", "twin: {dsn_env: 'sqlserver://u:NEVER_LOG@h'}",
	} {
		if _, err := config.LoadReadonlyTests(write(t, path, thin+"programs:\n  "+bad+"\n"), false); err == nil || strings.Contains(err.Error(), "NEVER_LOG") {
			t.Fatal("invalid unused credential accepted or disclosed")
		}
	}
}
