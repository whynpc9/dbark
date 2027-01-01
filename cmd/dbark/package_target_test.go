//go:build dm8 || kingbasees || oceanbase

package main_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/verify"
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

func (m *migration) packageProof(t *testing.T, drop string, emptyTarget func(*testing.T)) {
	t.Helper()
	var heap string
	for _, o := range m.plan.Tables() {
		if o.Name == "heap28" && o.Spool {
			heap = o.StableID
		}
	}
	if heap == "" {
		t.Fatal("no spooled heap")
	}
	first := m.exportPackage(t, "first")
	fault := *m
	fault.bin = testkit.BuildTagged(t, "dbark", targetTag(m.plan.Target.Kind)+",dbarkfaults")
	fault.env = append(slices.Clone(m.env), "DBARK_TEST_POINT=after_package_seal")
	if fault.cli(t, 99, m.exportArgs("offline")...) != "" {
		t.Fatal("published unconfirmed seal")
	}
	before := exportFiles(t, m.file("offline"))
	m.hash = m.exportPackage(t, "offline")
	if first == m.hash || !maps.Equal(before, exportFiles(t, m.file("offline"))) {
		t.Fatal("seal retry changed authenticated files")
	}
	// Loading and verifying the package must survive removal of both
	// source credentials and the underlying tables.
	m.db.SQL(t, drop)
	m.env[0] = "SRC8="
	if err := os.Remove(m.file("freeze.json")); err != nil {
		t.Fatal(err)
	}
	t.Run("authentication", func(t *testing.T) { m.rejectPackageChanges(t, heap, first) })
	const page = 6*32 + 28
	m.limitPackageScratch(t, m.file("offline"), page-1)
	m.cli(t, 3, m.importArgs("refused")...)
	if _, err := os.Stat(m.file("refused")); !os.IsNotExist(err) {
		t.Fatal("preflight started a run")
	}
	emptyTarget(t)
	m.limitPackageScratch(t, m.file("offline"), page)
	m.cli(t, 0, m.importArgs("run")...)
	m.cli(t, 0, "verify", "--run-dir", "run", "--package", "offline")
	var report verify.Report
	if err := artifact.Decode([]byte(readFile(t, m.file("run/verify.json"))), &report); err != nil || !report.ReadyForCutover || report.SourceProof != "sealed_independent_scan" || report.CaptureHash != m.hash || len(report.PackageHash) != 64 || report.Coverage.Matched != 3 {
		t.Fatal("missing independent offline proof", err)
	}
}

func (m *migration) captureSpool(t *testing.T, fault testkit.Binary, interrupt bool) []capture.Chunk {
	t.Helper()
	var first, path string
	if interrupt {
		stop := *m
		stop.bin = fault
		stop.env = append(slices.Clone(m.env), "DBARK_TEST_POINT=after_heap_block")
		stop.capture(t, "capture.json", 99)
		dir := m.file("scratch/tables-" + artifact.SHA256([]byte(m.file("capture.json"))))
		for _, p := range []string{m.file("capture.json"), filepath.Join(dir, "manifest.dbk")} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatal("early approval")
			}
		}
		path = filepath.Join(dir, m.plan.Tables()[0].StableID+"-00000000.data")
		first = readFile(t, path)
	}
	sealed := m.capture(t, "capture.json", 0)
	if sealed.Archive == nil || sealed.Archive.Mode != "table_spool" || len(sealed.Tables) != 1 || len(sealed.Tables[0].Chunks) != 3 || sealed.Tables[0].Rows != 5 {
		t.Fatal("missing spooled rows")
	}
	chunks := sealed.Tables[0].Chunks
	for _, chunk := range chunks {
		if chunk.After != nil || chunk.Through != nil {
			t.Fatal("invented heap cursor")
		}
	}
	if interrupt && (len(first) == 0 || readFile(t, path) == first) {
		t.Fatal("reused partial unkeyed export")
	}
	return chunks
}
