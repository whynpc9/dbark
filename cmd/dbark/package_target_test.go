//go:build dm8 || kingbasees

package main_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/capture"
)

func (m migration) importArgs(dir string) []string {
	return []string{"apply", "--package", "offline", "--expected-plan-hash", m.plan.PlanHash, "--expected-capture-hash", m.hash, "--run-dir", dir, "--yes"}
}

func (m migration) exportPackage(t *testing.T, name string) string {
	t.Helper()
	var h capture.Header
	if json.Unmarshal([]byte(m.cli(t, 0, m.exportArgs(name)...)), &h) != nil || h.PlanHash != m.plan.PlanHash || len(h.CaptureHash) != 64 || h.ReadyForCutover {
		t.Fatal("invalid package approval")
	}
	return h.CaptureHash
}

func (m migration) rejectPackageChanges(t *testing.T, heap, firstHash string) {
	t.Helper()
	refuse := func() {
		t.Helper()
		m.cli(t, 7, m.importArgs("refused")...)
		if _, err := os.Lstat(m.file("refused")); !os.IsNotExist(err) {
			t.Fatal("started a run before authentication")
		}
	}
	wrong := m
	wrong.hash = ""
	wrong.cli(t, 2, wrong.importArgs("refused")...)
	wrong.hash = firstHash
	wrong.cli(t, 7, wrong.importArgs("refused")...)
	wrong = m
	wrong.env = append(slices.Clone(m.env), "KEY8="+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{88}, 32)))
	wrong.cli(t, 7, wrong.importArgs("refused")...)
	name := heap + "-00000002.data"
	file := m.file("offline/" + name)
	original := []byte(readFile(t, file))
	for _, replacement := range [][]byte{
		original[:len(original)-1],
		[]byte(readFile(t, m.file("first/"+name))),
		[]byte(readFile(t, m.file("offline/"+heap+"-00000000.data"))),
	} {
		writeFile(t, file, replacement)
		refuse()
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	refuse()
	if err := os.Symlink(m.file("first/"+name), file); err != nil {
		t.Fatal(err)
	}
	refuse()
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	writeFile(t, file, original)
	extra := m.file("offline/" + heap + "-10000000.data")
	writeFile(t, extra, original)
	refuse()
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	seal := m.file("offline/manifest.dbk")
	raw := []byte(readFile(t, seal))
	writeFile(t, seal, raw[:len(raw)/2])
	refuse()
	writeFile(t, seal, raw)
	writeFile(t, m.file("migration.yaml"), []byte(strings.Replace(m.yaml, "namespace: "+m.plan.Target.Namespace+",", "namespace: other_target,", 1)))
	refuse()
	writeFile(t, m.file("migration.yaml"), []byte(m.yaml))
}
