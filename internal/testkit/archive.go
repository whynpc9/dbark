package testkit

import (
	"encoding/json"
	"os/exec"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
)

// CheckArchive checks both module content and the exact versioned ZIP.
func CheckArchive(t testing.TB, d profile.Driver) {
	t.Helper()
	out, err := exec.Command("go", "mod", "download", "-json", d.Module+"@"+d.Version).Output()
	if err != nil {
		t.Fatal(err)
	}
	var mod struct{ Zip, Sum string }
	if err := json.Unmarshal(out, &mod); err != nil {
		t.Fatal(err)
	}
	sum, err := profile.FileSHA256(mod.Zip)
	if err != nil || sum != d.SHA256 || mod.Sum != d.Sum {
		t.Fatalf("archive does not match lock for %s %s", d.Module, d.Version)
	}
}
