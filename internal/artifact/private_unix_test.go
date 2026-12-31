//go:build unix

package artifact

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivatePathsRejectPermissiveDirectoriesAndLinks(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "run")
	r, err := NewPrivateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if _, err := NewPrivateRoot(dir); err == nil {
		t.Fatal("claimed existing state")
	}
	if err := os.Chmod(dir, 0750); err != nil {
		t.Fatal(err)
	}
	if _, err := PrivateRoot(dir, true); err == nil {
		t.Fatal("group-readable state")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := PrivateRoot(filepath.Join(link, "created"), true); err == nil {
		t.Fatal("symlink ancestor")
	}
	if _, err := os.Lstat(filepath.Join(dir, "created")); !os.IsNotExist(err) {
		t.Fatal("wrote through symlink")
	}
	file := filepath.Join(dir, "data")
	if err := os.WriteFile(file, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadPrivate(dir, "data", 2); err != nil || string(b) != "ok" {
		t.Fatal("private read", err)
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPrivate(dir, "data", 2); err == nil {
		t.Fatal("public file")
	}
	if err := os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(base, "copy")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPrivate(dir, "data", 2); err == nil {
		t.Fatal("hard-linked file")
	}
}
