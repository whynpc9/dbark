package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

func TestCLI(t *testing.T) {
	bin := testkit.Build(t, "dbark")
	example := filepath.Join("..", "..", "examples", "migration.yaml")
	t.Run("version", func(t *testing.T) {
		r := bin.Run(t, "version", "--verbose")
		var v struct {
			Version  string
			Adapters []string
			Build    struct {
				Go   string `json:"go_version"`
				OS   string
				Arch string
			}
			Protocols map[string]int
			Ready     *bool `json:"ready_for_cutover"`
		}
		if r.Code != 0 || r.Stderr != "" || json.Unmarshal([]byte(r.Stdout), &v) != nil ||
			v.Version == "" || v.Adapters == nil || v.Build.Go == "" || v.Build.OS != runtime.GOOS ||
			v.Build.Arch != runtime.GOARCH || v.Protocols["cli"] != 1 || v.Protocols["config"] != 1 ||
			v.Ready == nil || *v.Ready {
			t.Fatalf("invalid version response: %+v", r)
		}
	})
	t.Run("progress and JSON", func(t *testing.T) {
		r := bin.Run(t, "check-config", "--config", example)
		var result struct{ Status string }
		if r.Code != 0 || json.Unmarshal([]byte(r.Stdout), &result) != nil ||
			result.Status != "config_valid" || !strings.Contains(r.Stderr, "checking") {
			t.Fatalf("unexpected output: %+v", r)
		}
		out := filepath.Join(t.TempDir(), "result.json")
		file := bin.Run(t, "check-config", "--config", example, "--out", out)
		got, err := os.ReadFile(out)
		if file.Code != 0 || file.Stdout != "" || file.Stderr != r.Stderr || err != nil || string(got) != r.Stdout {
			t.Fatalf("file output: %+v %v", file, err)
		}
		if again := bin.Run(t, "version", "--out", out); again.Code != 7 || again.Stdout != "" {
			t.Errorf("expected refusal to overwrite: %+v", again)
		}
		if runtime.GOOS != "windows" {
			if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("result file must be private")
			}
			link := out + ".link"
			if err := os.Symlink(out, link); err != nil {
				t.Fatal(err)
			}
			if again := bin.Run(t, "version", "--out", link); again.Code != 7 || again.Stdout != "" {
				t.Errorf("expected refusal to follow output symlink: %+v", again)
			}
		}
		if after, err := os.ReadFile(out); err != nil || string(after) != r.Stdout {
			t.Fatal("existing output changed")
		}
	})
	t.Run("reject blanket lossy policy", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		for _, value := range []string{"true", "yes", "on"} {
			input := "format_version: 1\n" +
				"source: {kind: sqlserver, dsn_env: SOURCE_DSN}\n" +
				"target: {kind: dm8, dsn_env: TARGET_DSN, namespace: fresh}\n" +
				"policy: {allow_lossy: " + value + "}\n"
			if err := os.WriteFile(path, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			r := bin.Run(t, "check-config", "--config", path)
			if r.Code != 2 || r.Stdout != "" || !strings.Contains(r.Stderr, "allow_lossy") {
				t.Errorf("allow_lossy=%s: expected policy error, got %+v", value, r)
			}
		}
	})
	t.Run("usage and redaction", func(t *testing.T) {
		const marker = "DO_NOT_ECHO"
		bad := filepath.Join(t.TempDir(), "bad.yaml")
		if err := os.WriteFile(bad, []byte("source: {dsn: 'postgres://"+marker+"'}"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{}, {marker}, {"version", "--dsn=postgres://" + marker}, {"version", "--verbose=" + marker},
			{"check-config"}, {"check-config", "--config", bad},
			{"check-config", "--config", example, "--dsn", marker},
			{"check-config", "--config", example, marker},
		} {
			r := bin.Run(t, args...)
			if r.Code != 2 || r.Stdout != "" || r.Stderr == "" || strings.Contains(r.Stderr, marker) {
				t.Errorf("expected sanitized usage error, got %+v", r)
			}
		}
	})
}

func TestSourceFixtures(t *testing.T) {
	for _, kind := range []string{"sqlserver", "postgresql"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			db := testkit.StartDatabase(t, kind)
			db.SQL(t, "CREATE TABLE dbark_fixture (id int PRIMARY KEY); INSERT INTO dbark_fixture VALUES (41);")
			if got := db.SQL(t, "SELECT id + 1 FROM dbark_fixture;"); got != "42" {
				t.Fatalf("native readback: %q", got)
			}
		})
	}
}
