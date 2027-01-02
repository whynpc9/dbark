package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
)

func TestClaimIsNoInputOfAnything(t *testing.T) {
	r, o := start(t)
	path := filepath.Join(r.Dir, o.StableID, MetaFile)
	read := func() (*Workspace, string) {
		t.Helper()
		w, err := r.Workspace(o)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { w.Close() })
		text, _ := os.ReadFile(path)
		return w, string(text)
	}
	w, free := read()
	if err := w.Admit(""); err != nil {
		t.Fatal("free object", err)
	}
	if err := w.Admit("x"); !errors.Is(err, ErrNotHeld) {
		t.Fatal("token for a free object", err)
	}
	h, token := NewHolder("a", "host")
	sum := w.seal.Hash
	if err := w.Claim(h); err != nil || w.seal.Hash != sum {
		t.Fatal("the claim changed the manifest hash", err)
	}
	w, text := read()
	if strings.Contains(text, token) || w.Holder() == nil || *w.Holder() != h || w.seal.Hash != sum {
		t.Fatal("holder", text)
	}
	var claimed *ClaimedError
	if err := w.Admit(""); !errors.As(err, &claimed) || claimed.Holder != h {
		t.Fatal(err)
	}
	if err := w.Admit(token + "x"); !errors.As(err, &claimed) {
		t.Fatal(err)
	}
	if err := w.Admit(token); err != nil {
		t.Fatal(err)
	}
	second, _ := NewHolder("b", "host")
	if err := w.Claim(second); !errors.As(err, &claimed) {
		t.Fatal("claimed twice", err)
	}
	// Every other write keeps the claim.
	if err := errors.Join(w.Record("lint", true, Inputs{InTarget: "1"}, "x"), w.Refresh(Inputs{})); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Init(o, draft("2")); err != nil || r.Holder(o.StableID) == nil {
		t.Fatal("init dropped the claim", err)
	}
	if _, err := r.Release(o.StableID, second.ClaimID); !errors.As(err, &claimed) {
		t.Fatal("released the wrong claim", err)
	}
	if got, err := r.Release(o.StableID, h.ClaimID); err != nil || got != h {
		t.Fatal(err)
	}
	if _, err := r.Release(o.StableID, h.ClaimID); !errors.Is(err, ErrNotHeld) {
		t.Fatal(err)
	}
	if _, text := read(); strings.Contains(text, "holder") || free == "" {
		t.Fatal("holder left behind")
	}
}

func TestRejectMalformedStoredClaimID(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	h, _ := NewHolder("a", "host")
	if err := w.Claim(h); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(r.Dir, o.StableID, MetaFile)
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"abc", "0123456789abcde ", "0123456789abcdef0", "0123456789abcdeg"} {
		// Holder is deliberately outside the manifest hash. Its public ID
		// still has to be a single, well-formed argument to prog release.
		edited := strings.Replace(string(text), h.ClaimID, id, 1)
		if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := r.Workspace(o); !errors.Is(err, artifact.ErrInvalid) {
			if got != nil {
				got.Close()
			}
			t.Fatalf("accepted claim ID %q: %v", id, err)
		}
	}
}

// Version 1 had no holder. It is read as it is and stored as version 2 by
// the next writer.
func TestVersion1IsUpgradedByTheNextWrite(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	old := w.seal.manifest
	meta := w.Meta
	meta.Privacy = nil // version 1 had no privacy block
	old.Data, err = json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	old.FormatVersion = 1
	if err := w.seal.publish(&old); err != nil {
		t.Fatal(err)
	}
	again, err := r.Workspace(o)
	if err != nil || again.seal.FormatVersion != 1 {
		t.Fatal("version 1 refused", err)
	}
	defer again.Close()
	if err := again.Assess(Inputs{}); err != nil || again.seal.FormatVersion != 1 {
		t.Fatal("a reader wrote", err)
	}
	if err := again.Refresh(Inputs{}); err != nil || again.seal.FormatVersion != FormatVersion {
		t.Fatal("not upgraded", err)
	}
	h, _ := NewHolder("a", "")
	bad := again.seal.manifest
	bad.FormatVersion, bad.Holder = 1, &h
	if err := again.seal.publish(&bad); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Workspace(o); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal("version 1 with a holder", err)
	}
}

// Status and next read while a command writes. They must never report
// tampering, and must see it when it is real.
func TestReadersNeedNoLock(t *testing.T) {
	r, o := start(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		w, err := r.Workspace(o)
		if err != nil {
			t.Error(err)
			return
		}
		defer w.Close()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			in := Inputs{InTarget: fmt.Sprint(i)}
			if err := errors.Join(w.Derive(draft(fmt.Sprint(i))), w.Record("lint", true, in, i), w.Record("compile", i%2 == 0, in, i)); err != nil {
				t.Error(err)
				return
			}
		}
	})
	for range 4 {
		wg.Go(func() {
			for range 300 {
				w, err := r.Workspace(o)
				if err != nil {
					t.Error("a reader met a writer: ", err)
					return
				}
				w.Close()
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for range 300 {
		if w, err := r.Workspace(o); err == nil {
			w.Close()
		}
	}
	close(stop)
	<-done
	if err := os.WriteFile(filepath.Join(r.Dir, o.StableID, SourceFile), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Workspace(o); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal("tampering not seen", err)
	}
}

// An agent may save its file by renaming while somebody asks for the status.
func TestAgentFileReplacedWhileRead(t *testing.T) {
	r, o := start(t)
	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	dir := filepath.Join(r.Dir, o.StableID)
	save := func() error {
		temp := filepath.Join(dir, "draft.tmp")
		return errors.Join(os.WriteFile(temp, []byte("x"), 0644), os.Rename(temp, filepath.Join(dir, TargetFile)))
	}
	if err := save(); err != nil {
		t.Fatal(err)
	}
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				if err := save(); err != nil {
					t.Error(err)
					return
				}
			}
		}
	})
	for range 20000 {
		if data, err := w.Agent(TargetFile); err != nil || string(data) != "x" {
			t.Error(data, err)
			break
		}
	}
	close(stop)
	wg.Wait()
}
