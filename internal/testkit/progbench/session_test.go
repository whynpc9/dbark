package progbench

import (
	"os"
	"strconv"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
)

// Unit inputs only. The real runner separately invokes the CLI executable
// and hashes it. Source archives cannot prove a checkout revision.
func TestBuildIdentity(t *testing.T) {
	const root = "../../.."
	if _, err := os.Stat(root + "/.git"); os.IsNotExist(err) {
		t.Skip("not a git checkout")
	}
	b, err := os.ReadFile("session_test.go")
	if err != nil {
		t.Fatal(err)
	}
	versions := protocols()
	wire := map[string]any{"status": "version", "version": "dev", "adapters": []string{"dm8"},
		"build": map[string]string{"go_version": "test", "os": "linux", "arch": "amd64"}, "protocols": versions}
	read := func() (Build, error) { return ReadBuild(root, "session_test.go", "dm8", string(encoded(t, wire))) }
	build, err := read()
	if err != nil || build.Version != "dev" || build.BinaryHash != artifact.SHA256(b) || len(build.Revision) != 40 || build.Platform != "linux/amd64" {
		t.Fatal("lost development build identity")
	}
	if build.Protocols["prog_test"] != difftest.ReportVersion ||
		build.Comparison != "prog_difftest_v"+strconv.Itoa(build.Protocols["prog_difftest_rules"]) {
		t.Fatal("lost the independent report format or comparison rules")
	}
	wire["version"] = "v1.0.0-rc.1"
	release, err := read()
	if err != nil || release.Version != wire["version"] || release.Revision != build.Revision {
		t.Fatal("lost release build identity")
	}
	for k, v := range versions {
		versions[k] = v + 1
		if _, err := read(); err == nil {
			t.Error("accepted a different protocol", k)
		}
		versions[k] = v
	}
	delete(versions, "prog_difftest_rules")
	if _, err := read(); err == nil {
		t.Fatal("accepted a report format without its comparison rules")
	}
	versions["prog_difftest_rules"] = difftest.RulesVersion
	wire["adapters"] = []string{"other"}
	if _, err := read(); err == nil {
		t.Fatal("accepted a missing adapter")
	}
}
