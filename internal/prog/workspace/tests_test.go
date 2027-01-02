package workspace

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func evidence(t *testing.T, w *Workspace) string {
	t.Helper()
	text, err := json.Marshal([]any{w.State, w.Reason, w.Evidence, w.seal.Files[ResultFile("test")]})
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// A diagnosis and a waiver are files beside the evidence. A crash while one
// is written must lose neither.
func TestFilesBesideTheEvidence(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	in := Inputs{InTarget: "1"}
	for _, g := range Stages {
		if err := w.Record(g.Name, true, in, g.Name); err != nil {
			t.Fatal(err)
		}
		if g.State == Tested {
			break // The test report precedes any operator decision.
		}
	}
	if w.State != Tested {
		t.Fatal(w.State, w.Reason)
	}
	before := evidence(t, w)
	for _, side := range []string{"source", "target"} {
		if err := w.Diagnose(side, map[string]string{"side": side}); err != nil || evidence(t, w) != before {
			t.Fatal(side, err)
		}
		for _, g := range Stages {
			if DiagnosisFile(side) == ResultFile(g.Name) {
				t.Fatal("a diagnosis takes the place of a result")
			}
		}
	}
	dir := filepath.Join(r.Dir, o.StableID)
	for name, write := range map[string]func(*Workspace) error{
		DiagnosisFile("target"): func(w *Workspace) error { return w.Diagnose("target", "new") },
		ConsentFile:             func(w *Workspace) error { return w.Consent([]byte("{}")) },
		WaiverFile:              func(w *Workspace) error { return w.Waive([]byte("{}")) },
		ReadonlyApprovalFile:    func(w *Workspace) error { return w.AuthorizeReadonly([]byte("{}")) },
	} {
		// A directory in its place stops the replacement half way.
		path := filepath.Join(dir, filepath.FromSlash(name))
		old, _ := os.ReadFile(path)
		os.Remove(path)
		if err := os.MkdirAll(filepath.Join(path, "x"), 0700); err != nil {
			t.Fatal(err)
		}
		if write(w) == nil {
			t.Fatal(name, "was expected to fail")
		}
		w.Close()
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if old != nil {
			if err := os.WriteFile(path, old, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if w, err = r.Workspace(o); err != nil {
			t.Fatal(name, "no recovery", err)
		}
		if evidence(t, w) != before {
			t.Fatal(name, "the evidence changed")
		}
		if err := write(w); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
}

func TestSensitiveTestsStayPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes")
	}
	const key = "DBARK_WS_TESTS_KEY"
	t.Setenv(key, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	r, o := start(t)
	setPlanHash(t, r, strings.Repeat("1", 64))
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	path := filepath.Join(r.Dir, o.StableID, TestsDir, "a.yaml")
	if err := os.WriteFile(path, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if got, err := w.Tests(); err != nil || len(got.Files) != 1 {
		t.Fatal("an ordinary workspace", got, err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	cipher, ap := makeSampleApproval(t, key, r.RunID, o.StableID, w.ObjectDigest, r.PlanHash, "v")
	if err := w.ApproveRealSamples(cipher, ap, draft("1")); err != nil {
		t.Fatal(err)
	}
	if got, err := w.Tests(); err != nil || len(got.Files) != 1 {
		t.Fatal(got, err)
	}
	refused := func(what string) {
		t.Helper()
		if got, err := w.Tests(); !errors.Is(err, ErrSensitivePermissions) || got.Hash != "" {
			t.Fatal(what, got, err)
		}
		if _, err := w.Gather(nil, nil); !errors.Is(err, ErrSensitivePermissions) {
			t.Fatal(what, err)
		}
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	refused("file")
	if err := errors.Join(os.Chmod(path, 0600), os.Chmod(filepath.Dir(path), 0750)); err != nil {
		t.Fatal(err)
	}
	refused("directory")
	if st, err := os.Stat(filepath.Dir(path)); err != nil || st.Mode().Perm() != 0750 {
		t.Fatal("the mode was changed", st, err)
	}
	if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	// The approval survives what is written beside it.
	if err := errors.Join(w.Waive([]byte("{}")), w.Diagnose("source", "x")); err != nil || w.ActiveSampleApproval() == nil {
		t.Fatal(err, w.Privacy)
	}
}
