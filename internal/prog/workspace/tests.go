package workspace

import (
	"errors"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
)

// TestsDir holds the agent's cases.
const TestsDir = "tests"

const (
	maxTestFiles = 100
	maxTestBytes = 4 << 20
)

var testFile = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}\.yaml$`)

// Tests are the exact bytes of a suite. Strangers are entries that no case
// file can be. They belong to the hash as well, so nothing below tests/ goes
// unnoticed.
type Tests struct {
	Files     map[string][]byte
	Strangers []string
	Hash      string // empty without any entry
}

// Tests reads the whole directory. A file that cannot be read is a stranger,
// which a test run then refuses. In a sensitive workspace a file that others
// can read stops every command instead.
func (w *Workspace) Tests() (Tests, error) {
	t := Tests{Files: map[string][]byte{}}
	st, err := w.root.Lstat(TestsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return t, nil
	}
	if err != nil || !st.IsDir() {
		return t, artifact.ErrInvalid
	}
	sensitive := w.Privacy != nil && w.Privacy.Sensitive
	if sensitive {
		if err := checkRestrictedDir(w.root, TestsDir); err != nil {
			return t, err
		}
	}
	dir, err := w.root.Open(TestsDir)
	if err != nil {
		return t, artifact.ErrInvalid
	}
	entries, err := dir.ReadDir(maxTestFiles + 1)
	dir.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return t, artifact.ErrInvalid
	}
	list, total := []string{}, 0
	for _, e := range entries {
		name := path.Join(TestsDir, e.Name())
		if testFile.MatchString(e.Name()) && len(entries) <= maxTestFiles {
			text, err := readAgent(w.root, name, MaxTarget, sensitive)
			if errors.Is(err, ErrSensitivePermissions) {
				return Tests{}, err
			}
			if total += len(text); err == nil && total <= maxTestBytes {
				t.Files[name] = text
				list = append(list, name+":"+artifact.SHA256(text))
				continue
			}
		}
		t.Strangers = append(t.Strangers, name)
		list = append(list, name+":stranger")
	}
	if len(list) == 0 {
		return t, nil
	}
	slices.Sort(t.Strangers)
	slices.Sort(list)
	t.Hash, err = artifact.Hash(list)
	return t, err
}

func (w *Workspace) testDigest() (string, error) {
	t, err := w.Tests()
	return t.Hash, err
}

// Waivers returns the recorded decisions, or nil without any.
func (w *Workspace) Waivers() ([]byte, error) {
	if w.seal.Files[WaiverFile] == "" {
		return nil, nil
	}
	return w.Read(WaiverFile)
}

// Waive replaces the recorded decisions.
func (w *Workspace) Waive(data []byte) error {
	return w.keep(WaiverFile, data)
}

const ReadonlyApprovalFile = "results/readonly-approval.json"

// ReadonlyApproval returns the sealed authorization, never a loose file.
func (w *Workspace) ReadonlyApproval() ([]byte, error) {
	if w.seal.Files[ReadonlyApprovalFile] == "" {
		return nil, nil
	}
	return w.Read(ReadonlyApprovalFile)
}

// AuthorizeReadonly replaces just this object's production authorization.
func (w *Workspace) AuthorizeReadonly(data []byte) error {
	return w.keep(ReadonlyApprovalFile, data)
}

// Consents and Consent keep human decisions separate from the agent's
// disposition.json and from the evidence for any single test run.
func (w *Workspace) Consents() ([]byte, error) {
	if w.seal.Files[ConsentFile] == "" {
		return nil, nil
	}
	return w.Read(ConsentFile)
}

func (w *Workspace) Consent(data []byte) error { return w.keep(ConsentFile, data) }

// Diagnose stores what one side alone did. No evidence refers to this file,
// and the report of a full test stays as it is.
func (w *Workspace) Diagnose(side string, report any) error {
	data, err := encodeReport(report)
	if err != nil {
		return err
	}
	return w.keep(DiagnosisFile(side), data)
}

// DiagnosisFile never equals the ResultFile of a stage.
func DiagnosisFile(side string) string { return "results/diagnosis_" + side + ".json" }

func (w *Workspace) keep(name string, data []byte) error {
	if w.SamplesStale() {
		return ErrStale
	}
	return w.seal.commit(w.cleanupOrphanSample(map[string][]byte{name: data}), w.Meta)
}
