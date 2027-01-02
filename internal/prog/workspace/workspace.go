package workspace

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/triage"
)

// Files of one workspace.
const (
	MetaFile    = "meta.json"
	SourceFile  = "source.sql"
	OutlineFile = "outline.json"
	ContextFile = "context.json"

	TargetFile      = "target.sql"
	DispositionFile = "disposition.json"
	NotesFile       = "notes.md"        // never hashed
	ProvenanceFile  = "provenance.json" // never hashed

	// MaxTarget bounds the files that the agent writes.
	MaxTarget = 1 << 20
)

// ResultFile is where a stage leaves its report.
func ResultFile(stage string) string { return "results/" + stage + ".json" }

func owned(file string) bool {
	return file == SourceFile || file == OutlineFile || file == ContextFile || strings.HasPrefix(file, "results/") && strings.HasSuffix(file, ".json")
}

// Meta is the state file of a workspace, stored inside its manifest.
type Meta struct {
	StableID      string              `json:"stable_id"`
	QualifiedName string              `json:"qualified_name"`
	Kind          string              `json:"kind"`
	RunID         string              `json:"run_id"`
	ObjectDigest  string              `json:"object_digest"` // the source object as inspected
	State         State               `json:"state"`
	Reason        string              `json:"reason"`
	Evidence      map[string]Evidence `json:"evidence"`
}

type Workspace struct {
	Meta
	Object  inventory.Object
	Verdict triage.Item

	root *os.Root
	seal *sealed
}

func (w *Workspace) Close() error { return w.root.Close() }

// Draft is what `workspace init` writes for one object.
type Draft struct {
	Source, Outline, Context []byte
}

// Init creates a workspace or refreshes its owned files. It never touches
// what the agent wrote. Changed inputs move the state back by themselves.
func (r *Root) Init(o inventory.Object, d Draft) (created bool, err error) {
	digest, err := o.Digest()
	if err != nil {
		return false, err
	}
	files := map[string][]byte{SourceFile: d.Source, OutlineFile: d.Outline, ContextFile: d.Context}
	if _, err := r.root.Lstat(o.StableID); errors.Is(err, os.ErrNotExist) {
		// Build it aside, so that a crash never leaves half a workspace.
		temp := tempPrefix + rand.Text()
		if err := r.root.Mkdir(temp, 0700); err != nil {
			return false, err
		}
		dir, err := r.root.OpenRoot(temp)
		if err != nil {
			return false, err
		}
		s := &sealed{root: dir, name: MetaFile, manifest: manifest{FormatVersion: FormatVersion, Kind: "prog_workspace"}}
		meta := Meta{StableID: o.StableID, QualifiedName: o.QualifiedName, Kind: o.Kind, RunID: r.RunID, ObjectDigest: digest,
			State: Pending, Reason: "no_target", Evidence: map[string]Evidence{}}
		err = errors.Join(dir.Mkdir("tests", 0700), dir.Mkdir("results", 0700), s.commit(files, meta), dir.Close())
		if err == nil {
			err = r.root.Rename(temp, o.StableID)
		}
		if err != nil {
			return false, errors.Join(err, r.root.RemoveAll(temp))
		}
		return true, artifact.SyncDirectory(r.root)
	}
	w, err := r.open(o.StableID)
	if err != nil {
		return false, err
	}
	defer w.Close()
	w.ObjectDigest, w.QualifiedName = digest, o.QualifiedName
	return false, w.seal.commit(files, w.Meta)
}

func (r *Root) open(id string) (*Workspace, error) {
	st, err := r.root.Lstat(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoWorkspace
	}
	if err != nil || !st.IsDir() {
		return nil, artifact.ErrInvalid
	}
	root, err := r.root.OpenRoot(id)
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	w := &Workspace{root: root}
	now, err := root.Stat(".")
	if err == nil && !os.SameFile(st, now) {
		err = artifact.ErrInvalid
	}
	if err == nil {
		w.seal, err = open(root, MetaFile, "prog_workspace", owned, &w.Meta)
	}
	if err == nil && (w.StableID != id || w.RunID != r.RunID || w.seal.Files[SourceFile] == "" || w.seal.Files[OutlineFile] == "" || w.seal.Files[ContextFile] == "") {
		err = artifact.ErrInvalid
	}
	if err != nil {
		root.Close()
		return nil, artifact.ErrInvalid
	}
	if w.Evidence == nil {
		w.Evidence = map[string]Evidence{}
	}
	return w, nil
}

// Workspace opens and checks the workspace of an inventory object.
func (r *Root) Workspace(o inventory.Object) (*Workspace, error) {
	w, err := r.open(o.StableID)
	if err != nil {
		return nil, err
	}
	if w.Verdict, err = r.Verdict(o.StableID); err != nil {
		w.Close()
		return nil, err
	}
	w.Object = o
	return w, nil
}

// Exists reports whether an object has a workspace, without checking it.
func (r *Root) Exists(id string) bool {
	_, err := r.root.Lstat(id)
	return err == nil
}

// Read returns an owned file that was verified when the workspace opened.
// It is verified again, so the caller uses exactly the recorded bytes.
func (w *Workspace) Read(name string) ([]byte, error) {
	data, err := w.seal.read(name)
	if err != nil || artifact.SHA256(data) != w.seal.Files[name] {
		return nil, artifact.ErrInvalid
	}
	return data, nil
}

// Agent reads a file that the agent owns. The result is nil when absent.
func (w *Workspace) Agent(name string) ([]byte, error) {
	data, err := readAgent(w.root, name, MaxTarget)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// Gather digests the files of the workspace. The caller adds the inputs that
// come from elsewhere. Target must be the bytes that the caller will use.
func (w *Workspace) Gather(target []byte, add Inputs) (Inputs, error) {
	in := Inputs{InSource: w.seal.Files[SourceFile], InOutline: w.seal.Files[OutlineFile], InContext: w.seal.Files[ContextFile]}
	if target != nil {
		in[InTarget] = artifact.SHA256(target)
	}
	disposition, err := w.Agent(DispositionFile)
	if err != nil {
		return nil, err
	}
	if disposition != nil {
		in[InDisposition] = artifact.SHA256(disposition)
	}
	for k, v := range add {
		in[k] = v
	}
	return in, nil
}

// current computes the state that the inputs justify right now.
func (w *Workspace) current(in Inputs) (State, string, error) {
	digest, err := w.Object.Digest()
	if err != nil {
		return "", "", err
	}
	switch {
	case w.Verdict.Verdict == triage.Excluded:
		return Excluded, strings.Join(w.Verdict.Reasons, ","), nil
	case digest != w.ObjectDigest:
		return Pending, SourceChanged, nil
	case w.Verdict.Verdict == triage.Blocked:
		return Blocked, strings.Join(w.Verdict.Reasons, ","), nil
	}
	state, reason := derive(w.Evidence, in)
	return state, reason, nil
}

// Assess updates the state in memory only. It lets a command look at a
// workspace that another command may be writing.
func (w *Workspace) Assess(in Inputs) error {
	state, reason, err := w.current(in)
	if err == nil {
		w.State, w.Reason = state, reason
	}
	return err
}

// Refresh stores the state that follows from the current inputs.
func (w *Workspace) Refresh(in Inputs) error {
	if err := w.Assess(in); err != nil {
		return err
	}
	return w.seal.commit(nil, w.Meta)
}

// Workable refuses objects that no stage may process.
func (w *Workspace) Workable() error {
	if w.State == Pending && w.Reason == SourceChanged {
		return ErrStale
	}
	if w.State == Blocked || w.State == Excluded {
		return &VerdictError{w.Verdict}
	}
	return nil
}

// VerdictError explains why triage keeps an object from the workflow.
type VerdictError struct{ Item triage.Item }

func (e *VerdictError) Error() string {
	return "triage verdict " + string(e.Item.Verdict) + ": " + strings.Join(e.Item.Reasons, ", ")
}

// Record stores the outcome of a stage together with its report. Evidence of
// later stages is dropped unless this only repeats the recorded outcome.
func (w *Workspace) Record(name string, passed bool, in Inputs, report any) error {
	text, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	s := stage(name)
	old, ran := w.Evidence[name]
	same := ran && old.Passed == passed && s.changed(old, in) == ""
	files := map[string][]byte{ResultFile(name): append(text, '\n')}
	w.Evidence[name] = Evidence{Passed: passed, Inputs: s.bind(in), Result: ResultFile(name), At: time.Now().UTC().Truncate(time.Second)}
	later := false
	for _, other := range Stages {
		if later && !same {
			delete(w.Evidence, other.Name)
			if w.seal.Files[ResultFile(other.Name)] != "" {
				files[ResultFile(other.Name)] = nil
			}
		}
		later = later || other.Name == name
	}
	if w.State, w.Reason, err = w.current(in); err != nil {
		return err
	}
	return w.seal.commit(files, w.Meta)
}

// Overlay returns the digests that the owned inputs would have after Derive.
func (d Draft) Overlay() Inputs {
	return Inputs{InSource: artifact.SHA256(d.Source), InOutline: artifact.SHA256(d.Outline), InContext: artifact.SHA256(d.Context)}
}

// Derive replaces the owned inputs with freshly computed ones. Unchanged
// files are not written.
func (w *Workspace) Derive(d Draft) error {
	return w.seal.commit(map[string][]byte{SourceFile: d.Source, OutlineFile: d.Outline, ContextFile: d.Context}, w.Meta)
}
