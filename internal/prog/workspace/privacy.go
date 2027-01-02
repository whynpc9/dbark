package workspace

import (
	"errors"
	"io/fs"
	"os"
	"path"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/secretscan"
)

// ErrSensitivePermissions explains why a sensitive workspace or real-sample
// approval refused overly permissive or linked files without modifying them.
var ErrSensitivePermissions = errors.New("sensitive workspace requires owner-only permissions (0600/0700) without symlinks or hard links on existing workspace files and tests/")

// Privacy records workspace sensitivity, fixture policy, secret-scan findings
// and any real-sample approval. Downstream review bundles consume it directly.
type Privacy struct {
	Sensitive      bool              `json:"sensitive"`
	FixtureMode    string            `json:"fixture_mode"`
	SecretScan     secretscan.Report `json:"secret_scan"`
	SampleApproval *samples.Approval `json:"sample_approval,omitempty"`
}

// ReviewPrivacy is the structured privacy summary exposed to review bundles.
type ReviewPrivacy struct {
	Sensitive      bool              `json:"sensitive"`
	FixtureMode    string            `json:"fixture_mode"`
	SecretScan     secretscan.Report `json:"secret_scan"`
	SampleApproval *samples.Approval `json:"sample_approval,omitempty"`
	Notices        []string          `json:"notices"`
}

func defaultPrivacy(scan secretscan.Report) Privacy {
	return Privacy{
		Sensitive:   false,
		FixtureMode: samples.ModeSynthetic,
		SecretScan:  normalizeScan(scan),
	}
}

func defaultPrivacyPtr(scan secretscan.Report) *Privacy {
	p := defaultPrivacy(scan)
	return &p
}

func normalizeScan(scan secretscan.Report) secretscan.Report {
	if scan.Rules == "" {
		scan.Rules = secretscan.Rules
	}
	if scan.Status == "" {
		scan.Status = secretscan.StatusClean
	}
	if scan.Limitation == "" {
		scan.Limitation = secretscan.Limitation
	}
	if scan.Findings == nil {
		scan.Findings = []secretscan.Finding{}
	}
	return scan
}

// SetSecretScan updates the in-memory scan report (for read-only peek).
func (w *Workspace) SetSecretScan(scan secretscan.Report) {
	if w.Privacy == nil {
		w.Privacy = defaultPrivacyPtr(scan)
		return
	}
	w.Privacy.SecretScan = normalizeScan(scan)
}

// SamplePending reports whether the previous writer crashed mid-transition
// while creating, replacing or removing samples/rows.enc.
func (w *Workspace) SamplePending() bool {
	if w.seal == nil || !w.seal.recovered {
		return false
	}
	_, ok := w.seal.Pending[samples.File]
	return ok
}

// SamplesStale reports whether an existing real-sample approval no longer
// matches the currently bound plan or was interrupted mid-commit.
func (w *Workspace) SamplesStale() bool {
	if w.Privacy == nil || w.Privacy.SampleApproval == nil {
		return false
	}
	if w.SamplePending() {
		return true
	}
	return w.planHash != "" && w.Privacy.SampleApproval.PlanHash != w.planHash
}

// ActiveSampleApproval returns a copy of the workspace's real-sample approval
// only when it is complete, matches the bound plan and matches the ciphertext
// recorded in the manifest.
func (w *Workspace) ActiveSampleApproval() *samples.Approval {
	if w.Privacy == nil || !w.Privacy.Sensitive || w.Privacy.FixtureMode != samples.ModeRealApproved ||
		w.Privacy.SampleApproval == nil || w.SamplesStale() {
		return nil
	}
	ap := *w.Privacy.SampleApproval
	if w.planHash != "" && ap.PlanHash != w.planHash {
		return nil
	}
	if w.seal == nil || w.seal.Files[samples.File] != ap.CiphertextSHA256 {
		return nil
	}
	return &ap
}

// ReviewPrivacy returns the privacy state and explicit review notices for
// downstream review bundle generation without exposing any literals or values.
func (w *Workspace) ReviewPrivacy() ReviewPrivacy {
	p := defaultPrivacy(secretscan.Report{})
	if w.Privacy != nil {
		p = *w.Privacy
	}
	notices := []string{"secret_scan_is_heuristic_only"}
	if p.SecretScan.ReviewRequired {
		notices = append(notices, "suspected_secrets_flagged")
	}
	if p.Sensitive || p.FixtureMode == samples.ModeRealApproved {
		notices = append(notices, "real_samples_sensitive_workspace")
	}
	if w.SamplesStale() {
		notices = append(notices, "real_samples_stale_reapproval_required")
	}
	return ReviewPrivacy{
		Sensitive:      p.Sensitive,
		FixtureMode:    p.FixtureMode,
		SecretScan:     p.SecretScan,
		SampleApproval: p.SampleApproval,
		Notices:        notices,
	}
}

func (w *Workspace) validatePrivacy() error {
	if w.Privacy == nil {
		return artifact.ErrInvalid
	}
	sc := w.Privacy.SecretScan
	if sc.Rules == "" || sc.Limitation == "" || sc.Findings == nil ||
		(sc.Status != secretscan.StatusClean && sc.Status != secretscan.StatusSuspectedSecrets) ||
		sc.ReviewRequired != (len(sc.Findings) > 0) {
		return artifact.ErrInvalid
	}
	pendingSum, samplePending := "", false
	if w.seal.recovered {
		pendingSum, samplePending = w.seal.Pending[samples.File]
	}
	haveSum := w.seal.Files[samples.File]
	switch w.Privacy.FixtureMode {
	case samples.ModeSynthetic:
		if w.Privacy.Sensitive || w.Privacy.SampleApproval != nil {
			return artifact.ErrInvalid
		}
		if !samplePending {
			if haveSum != "" {
				return artifact.ErrInvalid
			}
			return nil
		}
		// An interrupted ApproveRealSamples announced samples/rows.enc before
		// final meta publication; accept either absent or the announced digest.
		if pendingSum == "" || (haveSum != "" && haveSum != pendingSum) {
			return artifact.ErrInvalid
		}
		return nil
	case samples.ModeRealApproved:
		ap := w.Privacy.SampleApproval
		if !w.Privacy.Sensitive || ap == nil || ap.Verify() != nil ||
			ap.StableID != w.StableID || ap.ObjectDigest != w.ObjectDigest {
			return artifact.ErrInvalid
		}
		if !samplePending {
			if haveSum != ap.CiphertextSHA256 {
				return artifact.ErrInvalid
			}
		} else {
			// Accept interrupted removal (pendingSum == "") or interrupted
			// re-approval (pendingSum != "") without bricking the workspace.
			if haveSum != ap.CiphertextSHA256 && haveSum != pendingSum {
				return artifact.ErrInvalid
			}
		}
		return w.CheckSensitivePermissions()
	default:
		return artifact.ErrInvalid
	}
}

// CheckSensitivePermissions verifies that the workspace directory, tests/ and
// all existing agent files satisfy artifact.Restricted (owner-only 0600/0700,
// regular single-link files, no symlinks). It never modifies permissions on
// any file.
func (w *Workspace) CheckSensitivePermissions() error {
	if err := checkRestrictedDir(w.root, "."); err != nil {
		return err
	}
	if err := checkRestrictedDir(w.root, "tests"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, name := range []string{TargetFile, DispositionFile, NotesFile, ProvenanceFile} {
		if err := checkRestrictedFile(w.root, name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return checkRestrictedTree(w.root, "tests")
}

func checkRestrictedDir(root *os.Root, dir string) error {
	st, err := root.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
	}
	f, err := root.Open(dir)
	if err != nil {
		return errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(st, info) || !artifact.Restricted(f, info) {
		return errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
	}
	return nil
}

func checkRestrictedFile(root *os.Root, name string) error {
	st, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
	}
	f, err := root.Open(name)
	if err != nil {
		return errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(st, info) || !artifact.Restricted(f, info) {
		return errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
	}
	return nil
}

func checkRestrictedTree(root *os.Root, dir string) error {
	f, err := root.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
	}
	for _, e := range entries {
		name := path.Join(dir, e.Name())
		if e.Type()&fs.ModeSymlink != 0 {
			return errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
		}
		if e.IsDir() {
			if err := checkRestrictedDir(root, name); err != nil {
				return err
			}
			if err := checkRestrictedTree(root, name); err != nil {
				return err
			}
			continue
		}
		if err := checkRestrictedFile(root, name); err != nil {
			return err
		}
	}
	return nil
}

// ApproveRealSamples stores encrypted real sample rows, marks the workspace
// sensitive and commits the updated context and manifest atomically. Existing
// workspace files must already satisfy restricted permissions; no user file is
// ever chmodded.
func (w *Workspace) ApproveRealSamples(ciphertext []byte, ap samples.Approval, d Draft) error {
	if ap.Verify() != nil || ap.StableID != w.StableID || ap.ObjectDigest != w.ObjectDigest ||
		(w.planHash != "" && ap.PlanHash != w.planHash) ||
		artifact.SHA256(ciphertext) != ap.CiphertextSHA256 {
		return artifact.ErrInvalid
	}
	if err := w.CheckSensitivePermissions(); err != nil {
		return err
	}
	copyAp := ap
	w.Privacy = &Privacy{
		Sensitive:      true,
		FixtureMode:    samples.ModeRealApproved,
		SecretScan:     normalizeScan(d.SecretScan),
		SampleApproval: &copyAp,
	}
	files := map[string][]byte{
		SourceFile:   d.Source,
		OutlineFile:  d.Outline,
		ContextFile:  d.Context,
		samples.File: ciphertext,
	}
	return w.seal.commit(files, w.Meta)
}

// ReadSamples verifies the sealed encrypted sample file and decrypts it using
// the artifact encryption key named by keyEnv. It refuses stale or mismatched
// plan approvals.
func (w *Workspace) ReadSamples(keyEnv string) (samples.Bundle, error) {
	ap := w.ActiveSampleApproval()
	if ap == nil {
		return samples.Bundle{}, artifact.ErrInvalid
	}
	data, err := w.Read(samples.File)
	if err != nil {
		return samples.Bundle{}, err
	}
	return samples.Open(keyEnv, *ap, data, w.RunID)
}

// cleanupOrphanSample ensures a commit in synthetic mode never leaves an
// uncommitted samples/rows.enc behind after an interrupted ApproveRealSamples.
func (w *Workspace) cleanupOrphanSample(files map[string][]byte) map[string][]byte {
	if w.Privacy != nil && w.Privacy.FixtureMode == samples.ModeSynthetic && (w.seal.Files[samples.File] != "" || w.SamplePending()) {
		if files == nil {
			files = map[string][]byte{}
		}
		files[samples.File] = nil
	}
	return files
}
