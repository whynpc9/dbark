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
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/secretscan"
)

func setPlanHash(t *testing.T, r *Root, planHash string) {
	t.Helper()
	r.data.PlanHash = planHash
	if err := r.seal.commit(nil, r.data); err != nil {
		t.Fatal(err)
	}
	r.PlanHash = planHash
}

func makeSampleApproval(t *testing.T, keyEnv, runID, stableID, digest, planHash, secretVal string) ([]byte, samples.Approval) {
	t.Helper()
	bundle := samples.Bundle{
		RunID:        runID,
		StableID:     stableID,
		ObjectDigest: digest,
		PlanHash:     planHash,
		Tables: []samples.TableData{{
			StableID: strings.Repeat("2", 64),
			Name:     "Orders",
			Columns:  []string{"id", "note"},
			Rows:     [][]samples.Cell{{{Kind: "int", Value: "1"}, {Kind: "text", Value: secretVal}}},
		}},
	}
	cipher, ap, err := samples.Seal(keyEnv, bundle, "needed for edge case", 5, time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return cipher, ap
}

func TestSensitiveWorkspaceApprovalAndPermissionsNoChmod(t *testing.T) {
	const keyEnv = "DBARK_WS_PRIVACY_TEST_KEY"
	t.Setenv(keyEnv, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x55}, 32)))

	r, o := start(t)
	plan1 := strings.Repeat("1", 64)
	setPlanHash(t, r, plan1)

	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	if w.Privacy.Sensitive || w.Privacy.FixtureMode != samples.ModeSynthetic || w.Privacy.SampleApproval != nil {
		t.Fatalf("default workspace should be synthetic_only: %+v", w.Privacy)
	}
	rev := w.ReviewPrivacy()
	if rev.Sensitive || len(rev.Notices) != 1 || rev.Notices[0] != "secret_scan_is_heuristic_only" {
		t.Fatalf("unexpected default review privacy: %+v", rev)
	}

	dir := filepath.Join(r.Dir, o.StableID)
	secretVal := "REAL_ROW_VALUE_41"
	cipher, ap := makeSampleApproval(t, keyEnv, r.RunID, o.StableID, w.ObjectDigest, plan1, secretVal)
	d := draft("1")
	d.SecretScan = secretscan.Scan("DECLARE @pwd varchar(32) = 'WsFakePwd41!'", secretscan.Options{Dialect: "sqlserver"})

	if runtime.GOOS != "windows" {
		// Loose plain agent file must be refused WITHOUT modifying its mode.
		targetPath := filepath.Join(dir, TargetFile)
		if err := os.WriteFile(targetPath, []byte("draft"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := w.ApproveRealSamples(cipher, ap, d); !errors.Is(err, ErrSensitivePermissions) || !errors.Is(err, artifact.ErrInvalid) {
			t.Fatalf("expected ErrSensitivePermissions for 0644 target.sql, got %v", err)
		}
		if info, err := os.Lstat(targetPath); err != nil || info.Mode().Perm() != 0644 {
			t.Fatalf("ApproveRealSamples mutated target.sql mode: %v %v", info, err)
		}
		_ = os.Remove(targetPath)

		// Hard link to an external file must be refused WITHOUT touching the external file's mode.
		outside := filepath.Join(t.TempDir(), "outside.sql")
		if err := os.WriteFile(outside, []byte("outside"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(outside, targetPath); err == nil {
			if err := w.ApproveRealSamples(cipher, ap, d); !errors.Is(err, ErrSensitivePermissions) {
				t.Fatalf("expected ErrSensitivePermissions for hard-linked target.sql, got %v", err)
			}
			if info, err := os.Lstat(outside); err != nil || info.Mode().Perm() != 0644 {
				t.Fatalf("ApproveRealSamples mutated external hard-linked file mode: %v %v", info, err)
			}
			_ = os.Remove(targetPath)
		}

		// Owner-only 0600 agent file is accepted.
		if err := os.WriteFile(targetPath, []byte("draft"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.ApproveRealSamples(cipher, ap, d); err != nil {
		t.Fatal(err)
	}
	w.Close()

	// Reopen and verify review privacy and decryption.
	w2, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	defer w2.Close()
	if !w2.Privacy.Sensitive || w2.Privacy.FixtureMode != samples.ModeRealApproved || !w2.Privacy.SecretScan.ReviewRequired {
		t.Fatalf("unexpected privacy after approval: %+v", w2.Privacy)
	}
	rev2 := w2.ReviewPrivacy()
	if !rev2.Sensitive || len(rev2.Notices) != 3 {
		t.Fatalf("unexpected review privacy: %+v", rev2)
	}
	got, err := w2.ReadSamples(keyEnv)
	if err != nil || len(got.Tables) != 1 || got.Tables[0].Rows[0][1].Value != secretVal {
		t.Fatalf("ReadSamples failed: %+v %v", got, err)
	}
	rawMeta, _ := os.ReadFile(filepath.Join(dir, MetaFile))
	rawEnc, _ := os.ReadFile(filepath.Join(dir, samples.File))
	if strings.Contains(string(rawMeta), secretVal) || bytes.Contains(rawEnc, []byte(secretVal)) {
		t.Fatal("plaintext business value leaked on disk")
	}

	// Stranger file inside samples/ must fail.
	stranger := filepath.Join(dir, "samples", "plain.json")
	if err := os.WriteFile(stranger, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Workspace(o); err != artifact.ErrInvalid {
		t.Fatalf("stranger in samples/ not rejected: %v", err)
	}
	_ = os.Remove(stranger)

	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(dir, TargetFile), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Workspace(o); !errors.Is(err, ErrSensitivePermissions) {
			t.Fatalf("loose target.sql in sensitive workspace not rejected: %v", err)
		}
		if err := os.Chmod(filepath.Join(dir, TargetFile), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, samples.File), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Workspace(o); err != artifact.ErrInvalid {
			t.Fatalf("loose samples/rows.enc not rejected: %v", err)
		}
		if err := os.Chmod(filepath.Join(dir, samples.File), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, "samples"), 0755); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Workspace(o); !errors.Is(err, ErrSensitivePermissions) {
			t.Fatalf("loose samples directory not rejected: %v", err)
		}
	}
}

func TestRepeatInitPlanRebindAndSourceChange(t *testing.T) {
	const keyEnv = "DBARK_WS_PLAN_TEST_KEY"
	t.Setenv(keyEnv, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x66}, 32)))

	r, o := start(t)
	plan1 := strings.Repeat("1", 64)
	plan2 := strings.Repeat("2", 64)
	setPlanHash(t, r, plan1)

	w, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	cipher, ap := makeSampleApproval(t, keyEnv, r.RunID, o.StableID, w.ObjectDigest, plan1, "PLAN1_ROW")
	if err := w.ApproveRealSamples(cipher, ap, draft("1")); err != nil {
		t.Fatal(err)
	}
	w.Close()

	// 1. Repeat init with the SAME plan and SAME source preserves approval and samples.
	if created, err := r.Init(o, draft("1")); err != nil || created {
		t.Fatalf("repeat init same plan: created=%v err=%v", created, err)
	}
	wSame, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	if !wSame.Privacy.Sensitive || wSame.ActiveSampleApproval() == nil {
		t.Fatalf("same-plan repeat init dropped valid approval: %+v", wSame.Privacy)
	}
	if b, err := wSame.ReadSamples(keyEnv); err != nil || b.Tables[0].Rows[0][1].Value != "PLAN1_ROW" {
		t.Fatalf("ReadSamples after same-plan init: %+v %v", b, err)
	}
	wSame.Close()

	// 2. Re-binding a new plan invalidates samples, forbids reading them, marks
	// workspace stale (plan_changed), and Init clears the stale ciphertext.
	setPlanHash(t, r, plan2)
	wStale, err := r.Workspace(o)
	if err != nil {
		t.Fatalf("open after plan rebind must not brick workspace: %v", err)
	}
	if !wStale.SamplesStale() || wStale.ActiveSampleApproval() != nil {
		t.Fatalf("expected stale samples after plan rebind")
	}
	if _, err := wStale.ReadSamples(keyEnv); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatalf("ReadSamples must forbid mismatched plan, got %v", err)
	}
	if err := wStale.Assess(Inputs{InTarget: "1"}); err != nil {
		t.Fatal(err)
	}
	if wStale.State != Pending || wStale.Reason != PlanChanged || !errors.Is(wStale.Workable(), ErrStale) {
		t.Fatalf("expected pending/plan_changed/ErrStale, got %s/%s %v", wStale.State, wStale.Reason, wStale.Workable())
	}
	wStale.Close()

	dir := filepath.Join(r.Dir, o.StableID)
	if created, err := r.Init(o, draft("1")); err != nil || created {
		t.Fatalf("init after plan rebind: %v %v", created, err)
	}
	wReset, err := r.Workspace(o)
	if err != nil {
		t.Fatal(err)
	}
	if wReset.Privacy.Sensitive || wReset.Privacy.FixtureMode != samples.ModeSynthetic || wReset.Privacy.SampleApproval != nil {
		t.Fatalf("plan rebind init did not reset privacy: %+v", wReset.Privacy)
	}
	if _, err := os.Lstat(filepath.Join(dir, samples.File)); !os.IsNotExist(err) {
		t.Fatalf("stale samples/rows.enc not removed on plan rebind: %v", err)
	}
	// Approve fresh samples under plan2, then test source change invalidation.
	cipher2, ap2 := makeSampleApproval(t, keyEnv, r.RunID, o.StableID, wReset.ObjectDigest, plan2, "PLAN2_ROW")
	if err := wReset.ApproveRealSamples(cipher2, ap2, draft("1")); err != nil {
		t.Fatal(err)
	}
	wReset.Close()

	// 3. Source definition change resets approval and deletes samples/rows.enc.
	again, err := Publish(r.Dir, sample(t, "v2", "f", "g"))
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if err := again.Triaged(); err != nil {
		t.Fatal(err)
	}
	o2, _ := again.Find("dbo.f")
	stale, err := again.Workspace(o2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stale.ReadSamples(keyEnv); !errors.Is(err, artifact.ErrInvalid) {
		t.Errorf("old approval survived a new inventory before init: %v", err)
	}
	stale.Close()
	if created, err := again.Init(o2, draft("2")); err != nil || created {
		t.Fatal(created, err)
	}
	w3, err := again.Workspace(o2)
	if err != nil {
		t.Fatal(err)
	}
	defer w3.Close()
	if w3.Privacy.Sensitive || w3.Privacy.FixtureMode != samples.ModeSynthetic || w3.Privacy.SampleApproval != nil {
		t.Fatalf("stale approval not cleared on source change: %+v", w3.Privacy)
	}
	if _, err := os.Lstat(filepath.Join(dir, samples.File)); !os.IsNotExist(err) {
		t.Fatalf("stale samples/rows.enc not removed on source change: %v", err)
	}
}

func TestSampleCommitCrashRecovery(t *testing.T) {
	const keyEnv = "DBARK_WS_CRASH_TEST_KEY"
	t.Setenv(keyEnv, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x77}, 32)))
	plan1 := strings.Repeat("1", 64)
	plan2 := strings.Repeat("2", 64)

	t.Run("interrupted_approve_before_and_after_ciphertext_write", func(t *testing.T) {
		for _, writeCipher := range []bool{false, true} {
			r, o := start(t)
			setPlanHash(t, r, plan1)
			dir := filepath.Join(r.Dir, o.StableID)
			w, err := r.Workspace(o)
			if err != nil {
				t.Fatal(err)
			}
			cipher, ap := makeSampleApproval(t, keyEnv, r.RunID, o.StableID, w.ObjectDigest, plan1, "CRASH_ROW")
			// Simulate sealed.commit step 1: publish pending with old synthetic Meta.
			m := w.seal.manifest
			m.Pending = map[string]string{samples.File: ap.CiphertextSHA256}
			if err := w.seal.publish(&m); err != nil {
				t.Fatal(err)
			}
			if writeCipher {
				if err := replace(w.root, samples.File, cipher); err != nil {
					t.Fatal(err)
				}
			}
			w.Close()

			// Reopening must succeed (never bricked) and must refuse ReadSamples.
			wRec, err := r.Workspace(o)
			if err != nil {
				t.Fatalf("writeCipher=%v: open after crash failed: %v", writeCipher, err)
			}
			if !wRec.SamplePending() || wRec.Privacy.Sensitive {
				t.Fatalf("writeCipher=%v: unexpected recovered state: pending=%v privacy=%+v", writeCipher, wRec.SamplePending(), wRec.Privacy)
			}
			if _, err := wRec.ReadSamples(keyEnv); !errors.Is(err, artifact.ErrInvalid) {
				t.Fatalf("writeCipher=%v: ReadSamples should refuse uncommitted file: %v", writeCipher, err)
			}
			// A subsequent Derive cleans up any uncommitted ciphertext cleanly.
			if err := wRec.Derive(draft("1")); err != nil {
				t.Fatalf("writeCipher=%v: Derive recovery failed: %v", writeCipher, err)
			}
			wRec.Close()

			wClean, err := r.Workspace(o)
			if err != nil {
				t.Fatalf("writeCipher=%v: reopen after recovery failed: %v", writeCipher, err)
			}
			if wClean.SamplePending() || wClean.Privacy.Sensitive {
				t.Fatalf("writeCipher=%v: workspace still pending or sensitive: %+v", writeCipher, wClean.Privacy)
			}
			if _, err := os.Lstat(filepath.Join(dir, samples.File)); !os.IsNotExist(err) {
				t.Fatalf("writeCipher=%v: uncommitted samples/rows.enc left behind", writeCipher)
			}
			wClean.Close()
		}
	})

	t.Run("interrupted_removal_before_and_after_delete", func(t *testing.T) {
		for _, deleteCipher := range []bool{false, true} {
			r, o := start(t)
			setPlanHash(t, r, plan1)
			dir := filepath.Join(r.Dir, o.StableID)
			w, err := r.Workspace(o)
			if err != nil {
				t.Fatal(err)
			}
			cipher, ap := makeSampleApproval(t, keyEnv, r.RunID, o.StableID, w.ObjectDigest, plan1, "REMOVE_ROW")
			if err := w.ApproveRealSamples(cipher, ap, draft("1")); err != nil {
				t.Fatal(err)
			}
			// Simulate crash during Root.Init removing samples/rows.enc after plan rebind.
			setPlanHash(t, r, plan2)
			m := w.seal.manifest
			m.Pending = map[string]string{samples.File: ""}
			if err := w.seal.publish(&m); err != nil {
				t.Fatal(err)
			}
			if deleteCipher {
				if err := os.Remove(filepath.Join(dir, samples.File)); err != nil {
					t.Fatal(err)
				}
			}
			w.Close()

			// Reopening must succeed, mark samples stale, and refuse ReadSamples.
			wRec, err := r.Workspace(o)
			if err != nil {
				t.Fatalf("deleteCipher=%v: open after crash failed: %v", deleteCipher, err)
			}
			if !wRec.SamplePending() || !wRec.SamplesStale() {
				t.Fatalf("deleteCipher=%v: expected pending+stale", deleteCipher)
			}
			if _, err := wRec.ReadSamples(keyEnv); !errors.Is(err, artifact.ErrInvalid) {
				t.Fatalf("deleteCipher=%v: ReadSamples must fail during removal", deleteCipher)
			}
			// A regular command refreshes state before it reports ErrStale.
			// That must not commit the interrupted manifest as a finished one.
			if err := wRec.Refresh(Inputs{}); err != nil || !errors.Is(wRec.Workable(), ErrStale) {
				t.Fatalf("refresh during removal: %v, state %s", err, wRec.State)
			}
			wRec.Close()

			// Running Init finishes the removal and leaves a clean v3 synthetic workspace.
			if _, err := r.Init(o, draft("1")); err != nil {
				t.Fatalf("deleteCipher=%v: Init recovery failed: %v", deleteCipher, err)
			}
			wDone, err := r.Workspace(o)
			if err != nil {
				t.Fatalf("deleteCipher=%v: reopen after Init failed: %v", deleteCipher, err)
			}
			if wDone.SamplePending() || wDone.Privacy.Sensitive || wDone.Privacy.FixtureMode != samples.ModeSynthetic {
				t.Fatalf("deleteCipher=%v: unexpected final privacy: %+v", deleteCipher, wDone.Privacy)
			}
			if _, err := os.Lstat(filepath.Join(dir, samples.File)); !os.IsNotExist(err) {
				t.Fatalf("deleteCipher=%v: samples/rows.enc still exists", deleteCipher)
			}
			wDone.Close()
		}
	})
}

func TestLegacyV1AndV2UpgradeDerivesSecretScanFromSource(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run("v"+string(rune('0'+version)), func(t *testing.T) {
			r, o := start(t)
			dir := filepath.Join(r.Dir, o.StableID)
			secretSQL := "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @db_password varchar(64) = 'LegacySecretPass41!'\n  RETURN 1\nEND\n"
			// Build an authentic legacy v1 or v2 manifest with no privacy field.
			w0, err := r.open(o.StableID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, SourceFile), []byte(secretSQL), 0600); err != nil {
				t.Fatal(err)
			}
			legacyMeta := Meta{
				StableID:      w0.StableID,
				QualifiedName: w0.QualifiedName,
				Kind:          w0.Kind,
				RunID:         w0.RunID,
				ObjectDigest:  w0.ObjectDigest,
				State:         Pending,
				Reason:        "no_target",
				Evidence:      map[string]Evidence{},
			}
			data, err := json.Marshal(legacyMeta)
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]string{
				SourceFile:  artifact.SHA256([]byte(secretSQL)),
				OutlineFile: w0.seal.Files[OutlineFile],
				ContextFile: w0.seal.Files[ContextFile],
			}
			m := manifest{FormatVersion: version, Kind: "prog_workspace", Files: files, Data: data}
			var holder *Holder
			if version == 2 {
				h, _ := NewHolder("agent-old", "host")
				holder = &h
				m.Holder = holder
			}
			if m.Hash, err = m.sum(); err != nil {
				t.Fatal(err)
			}
			encoded, err := m.encode()
			if err != nil {
				t.Fatal(err)
			}
			w0.Close()
			if err := os.WriteFile(filepath.Join(dir, MetaFile), encoded, 0600); err != nil {
				t.Fatal(err)
			}

			// Read-only open MUST derive secret_scan from source.sql (never assume clean!).
			w, err := r.Workspace(o)
			if err != nil {
				t.Fatalf("open legacy v%d workspace failed: %v", version, err)
			}
			if w.Privacy == nil || w.Privacy.SecretScan.Status != secretscan.StatusSuspectedSecrets || !w.Privacy.SecretScan.ReviewRequired || len(w.Privacy.SecretScan.Findings) == 0 {
				t.Fatalf("legacy v%d must derive secret_scan from source.sql, got %+v", version, w.Privacy)
			}
			if version == 2 && (w.Holder() == nil || *w.Holder() != *holder) {
				t.Fatalf("legacy v2 holder lost: %+v", w.Holder())
			}
			// Fail the second file replacement, after the context changed but
			// before the new metadata (including privacy) could be committed.
			blocker := filepath.Join(dir, "results", "lint.json")
			if err := os.Mkdir(blocker, 0700); err != nil {
				t.Fatal(err)
			}
			filesToChange := map[string][]byte{ContextFile: []byte("new context"), ResultFile("lint"): []byte("{}")}
			if err := w.seal.commit(filesToChange, w.Meta); err == nil {
				t.Fatal("expected interrupted upgrade")
			}
			w.Close()
			if err := os.Remove(blocker); err != nil {
				t.Fatal(err)
			}
			w, err = r.Workspace(o)
			if err != nil {
				t.Fatalf("interrupted v%d upgrade prevented recovery: %v", version, err)
			}
			if !w.Privacy.SecretScan.ReviewRequired {
				t.Fatal("lost scan findings after interrupted upgrade")
			}
			// Claim on v1 upgrades to v2 cleanly without breaking meta; Refresh upgrades to v3.
			if version == 1 {
				h, _ := NewHolder("agent-new", "host")
				if err := w.Claim(h); err != nil {
					t.Fatalf("claim on legacy v1 failed: %v", err)
				}
				holder = &h
			}
			if err := w.Refresh(Inputs{}); err != nil {
				t.Fatalf("refresh upgrade to v3 failed: %v", err)
			}
			w.Close()

			wUp, err := r.Workspace(o)
			if err != nil {
				t.Fatalf("reopen upgraded v3 workspace failed: %v", err)
			}
			defer wUp.Close()
			if wUp.seal.FormatVersion != FormatVersion || wUp.Privacy.SecretScan.Status != secretscan.StatusSuspectedSecrets {
				t.Fatalf("upgraded workspace invalid: ver=%d privacy=%+v", wUp.seal.FormatVersion, wUp.Privacy)
			}
			if wUp.Holder() == nil || *wUp.Holder() != *holder {
				t.Fatalf("holder not preserved across v%d -> v3 upgrade: %+v", version, wUp.Holder())
			}
		})
	}
}
