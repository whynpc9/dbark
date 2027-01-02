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
			v.Protocols["inventory"] != 5 || v.Protocols["plan"] != 10 || v.Protocols["postgresql_inventory"] != 7 || v.Protocols["postgresql_plan"] != 12 || v.Protocols["postgresql_canonical"] != 3 || v.Protocols["canonical"] != 2 || v.Protocols["capture"] != 6 || v.Protocols["package"] != 1 || v.Protocols["verify"] != 9 || v.Protocols["recovery"] != 3 || v.Ready == nil || *v.Ready {
			t.Fatalf("invalid version response: %+v", r)
		}
		for name, version := range map[string]int{
			"prog_prereq": 1, "prereq_inventory": 8, "prereq_plan": 15, "prereq_verify": 10,
			"prog_workspace": 6, "prog_context": 5, "prog_status": 3, "prog_diagnosis": 4, "prog_samples": 1,
			"prog_sandbox": 3, "prog_compile": 3, "prog_consents": 1,
			"deferred_triggers": 1, "prog_triage": 1, "prog_scalar_case": 1, "prog_procedure_case": 2, "prog_trigger_case": 3,
			"prog_case": 3, "prog_test": 4, "prog_difftest_rules": 5, "prog_readonly_approval": 1,
			"prog_review": 4, "prog_approval": 4, "prog_provenance": 1, "prog_disposition": 2, "prog_difference_catalog": 3,
			"prog_plan": 3, "prog_deployment": 3, "prog_report": 3,
		} {
			if got := v.Protocols[name]; got != version {
				t.Errorf("%s version %d, want %d", name, got, version)
			}
		}
	})
	t.Run("recovery requires the target build", func(t *testing.T) {
		for _, cmd := range []string{"resume", "status"} {
			r := bin.Run(t, cmd, "--run-dir", "run", "--format", "json")
			if r.Code != 3 || r.Stdout != "" || !strings.Contains(r.Stderr, "dm8") {
				t.Fatal("missing recovery build gate", cmd)
			}
		}
	})
	t.Run("full verification requires the target build", func(t *testing.T) {
		r := bin.Run(t, "verify", "--run-dir", "run", "--level", "full")
		if r.Code != 3 || r.Stdout != "" || !strings.Contains(r.Stderr, "dm8") {
			t.Fatal("missing verification build gate")
		}
	})
	t.Run("cleanup requires the target build", func(t *testing.T) {
		r := bin.Run(t, "cleanup", "--run-dir", "run")
		if r.Code != 3 || r.Stdout != "" || !strings.Contains(r.Stderr, "dm8") {
			t.Fatal("missing cleanup build gate")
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
			{"verify"}, {"verify", "--run-dir", marker, "--level", "none"},
			{"cleanup"}, {"cleanup", "--run-dir", marker, "--yes"},
			{"cleanup", "--run-dir", marker, "--expected-cleanup-hash", marker},
			{"cleanup", "--run-dir", marker, "--dry-run", "--yes", "--expected-cleanup-hash", marker},
			{"cleanup", "--run-dir", marker, "--package", marker, "--plan", marker},
			{"migrate"}, {"migrate", "--work-dir", marker, "--dsn", marker},
			// Approvals can only be entered at a real terminal.
			{"tui"}, {"tui", "--work-dir", marker}, {"tui", "--expected-plan-hash", marker}, {"tui", "--yes"},
			{"resume"}, {"resume", "--run-dir", marker, "--yes"}, {"resume", "--run-dir", marker, "--freeze-evidence="},
			{"status"}, {"status", "--run-dir", marker, "--format", "xml"}, {"status", "--run-dir", marker, "--capture", marker},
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
