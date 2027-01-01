package load

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/plan"
)

func boundRun(t *testing.T) (string, Run, Binding) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	hash := artifact.SHA256([]byte("fixture"))
	r := Run{FormatVersion: FormatVersion, AttemptID: rand.Text(), Identity: Identity{
		RunID: rand.Text(), PlanHash: hash, CaptureHash: hash, EpochHash: hash, ProfileID: hash,
		SourceIdentity: hash, Encoding: capture.Encoding, Rules: plan.Rules, Strategy: "prepared_row",
		DestinationID: DestinationID{"target", hash, hash},
	}, Tables: []Generation{{hash, 1, 24}}}
	r.IdentityHash, _ = artifact.Hash(r.Identity)
	if err := r.bind(dir, hash); err != nil {
		t.Fatal(err)
	}
	if err := r.bind(dir, hash); err == nil {
		t.Fatal("replaced immutable binding")
	}
	b, err := ReadBinding(dir)
	if err != nil || b.Identity != r.Identity || !slices.Equal(b.Tables, r.Tables) {
		t.Fatal("failed to read immutable binding")
	}
	return dir, r, b
}

func TestBindingChecksProtocolsAndPhysicalTables(t *testing.T) {
	dir, _, b := boundRun(t)
	path := filepath.Join(dir, "recovery.json")
	for _, mutate := range []func(*Binding){
		func(b *Binding) { b.FormatVersion++ },
		func(b *Binding) { b.RunVersion++ },
		func(b *Binding) { b.Encoding = "unknown" },
		func(b *Binding) { b.Strategy = "unsafe" },
		// A successful disposable probe cannot authorize a different
		// migration strategy, even with internally consistent hashes.
		func(b *Binding) { b.Strategy = "parameter_array" },
		func(b *Binding) { b.Strategy = "prepared_multirow" },
		func(b *Binding) { b.Strategy = "copy" },
		func(b *Binding) { b.Strategy = "load_data" },
		func(b *Binding) { b.Strategy = "external_loader" },
		func(b *Binding) { b.Tables[0].Number++ },
		func(b *Binding) { b.Tables[0].PhysicalID = 0 },
		func(b *Binding) { b.ControlHash = "" },
	} {
		other := b
		other.Tables = slices.Clone(b.Tables)
		mutate(&other)
		other.IdentityHash, _ = artifact.Hash(other.Identity)
		other.Hash, _ = other.hash()
		if err := artifact.ReplaceJSON(path, other); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadBinding(dir); !errors.Is(err, artifact.ErrInvalid) {
			t.Fatal("accepted incompatible recovery binding")
		}
	}
	b.Tables[0].PhysicalID++
	if err := artifact.ReplaceJSON(path, b); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBinding(dir); err == nil {
		t.Fatal("accepted edited binding")
	}
}

type observer struct{ p Progress }

func (o observer) Progress(context.Context, string, Binding) (Progress, error) { return o.p, nil }
func (observer) Close() error                                                  { return nil }

func TestStatusNeverPromotesCache(t *testing.T) {
	dir, r, b := boundRun(t)
	path := filepath.Join(dir, "run.json")
	observe := func(want string) Status {
		t.Helper()
		s, err := Observe(t.Context(), dir, b, observer{Progress{Status: "LOADING", CompletedChunks: 1, LoadedRows: 2}})
		if err != nil || s.ReadyForCutover || s.CacheState != want || s.RunID != r.RunID || s.Target.LoadedRows != 2 {
			t.Fatal("local checkpoint overrode the observer", s, err)
		}
		return s
	}
	observe("missing")
	for _, raw := range []string{"", `{"status":"READY_FOR_CUTOVER"`, `{"status":"FAILED"}`, `"corrupt"`} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		observe("corrupt")
	}
	for _, raw := range []string{`{"format_version":9}`, `{"run_id":"other"}`, `{"encoding_version":"old","loaded_rows":"invalid"}`, `{"plan_hash":"other"}`} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		observe("identity_mismatch")
	}
	r.LoadedRows, r.CompletedChunks = 6, 3
	if err := r.save(dir, "READY_FOR_CUTOVER"); err != nil {
		t.Fatal(err)
	}
	s := observe("present")
	if !slices.Equal(s.Differences, []string{"status", "completed_chunks", "loaded_rows"}) || s.Cache == nil || s.Cache.LoadedRows != 6 {
		t.Fatal("did not report cached success", s)
	}
	r.Tables[0].PhysicalID++
	if err := r.save(dir, "LOADING"); err != nil {
		t.Fatal(err)
	}
	observe("identity_mismatch")
	if runtime.GOOS != "windows" {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("recovery.json", path); err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.cache(dir); !errors.Is(err, artifact.ErrInvalid) {
			t.Fatal("followed a cache symlink")
		}
	}
}

func TestPreparationCannotReplaceARecoveryBinding(t *testing.T) {
	_, r, _ := boundRun(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	preparing := r
	preparing.Tables = []Generation{}
	if err := preparing.save(dir, "PREPARING"); err != nil {
		t.Fatal(err)
	}
	if err := preparing.seal(dir, "preparation.json", "", true); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadResumeBinding(dir); err != nil || !b.Preparing || b.Identity != r.Identity {
		t.Fatal("no preparation proof", err)
	}
	if _, err := ReadBinding(dir); err == nil {
		t.Fatal("accepted preparation for verification")
	}
	if err := r.bind(dir, r.PlanHash); err != nil {
		t.Fatal(err)
	}
	b, err := ReadResumeBinding(dir)
	if err != nil || b.Preparing || !slices.Equal(b.Tables, r.Tables) {
		t.Fatal("ignored final binding", err)
	}
	if _, state, err := b.cache(dir); err != nil || state != "stale" {
		t.Fatal("cache stranded at the seal boundary", state, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "recovery.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadResumeBinding(dir); err == nil {
		t.Fatal("fell back from a torn final binding")
	}
}

func TestPreparationIsVersionedAndHasNoGenerations(t *testing.T) {
	_, _, b := boundRun(t)
	b.FormatVersion = 1
	b.Hash, _ = b.hash()
	if !b.valid() {
		t.Fatal("rejected v1 recovery binding")
	}
	b.Preparing = true
	b.Hash, _ = b.hash()
	if b.valid() {
		t.Fatal("accepted unversioned preparation")
	}
	b.FormatVersion = RecoveryVersion
	b.ControlHash = ""
	b.Hash, _ = b.hash()
	if b.valid() {
		t.Fatal("accepted pre-bound generations")
	}
	b.Tables = []Generation{}
	b.Hash, _ = b.hash()
	if !b.valid() {
		t.Fatal("valid preparation rejected")
	}
}
