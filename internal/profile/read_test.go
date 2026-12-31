package profile_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
)

func TestReadMeasuredProfile(t *testing.T) {
	dir := t.TempDir()
	profilePath := filepath.Join(dir, "profile.json")
	evidencePath := filepath.Join(dir, "evidence.json")
	fixture := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("../../evidence/dm8/gateway", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	p, e := fixture("profile.json"), fixture("evidence.json")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"", profilePath} {
		if r, err := profile.Read(name); err != nil || r.Tested("tls_verify") {
			t.Fatal("missing report must remain unverified")
		}
	}
	write(profilePath, p)
	if r, err := profile.Read(profilePath); err != nil || r.Tested("tls_verify") || r.Profile.ID == "" {
		t.Fatal("missing observation cannot authorize")
	}
	write(evidencePath, e)
	r, err := profile.Read(profilePath)
	if err != nil || !r.Tested("tls_verify") || r.Tested("native_tls_verify") {
		t.Fatal("wrong capability scope")
	}
	for _, changed := range []string{
		p + "{}", strings.Replace(p, "evidence.json", "../evidence.json", 1),
		strings.Replace(p, "UTF-8", "other", 1), strings.Replace(p, "unverified", "supported", 1),
		strings.Replace(p, `"capabilities": {`, `"capabilities": {}, "capabilities": {`, 1),
	} {
		write(profilePath, changed)
		if _, err := profile.Read(profilePath); err == nil {
			t.Fatal("accepted altered profile")
		}
	}
	write(profilePath, p)
	write(evidencePath, e+" ")
	if _, err := profile.Read(profilePath); err == nil {
		t.Fatal("evidence byte change was ignored")
	}
}
