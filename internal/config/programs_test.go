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
