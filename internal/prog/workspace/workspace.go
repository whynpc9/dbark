package workspace

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/samples"
	"github.com/whynpc9/dbark/internal/prog/secretscan"
	"github.com/whynpc9/dbark/internal/prog/triage"
)

// Files of one workspace.
const (
	ReviewFile  = "results/review.json"
	ReviewMD    = "results/review.md"
	MetaFile    = "meta.json"
	SourceFile  = "source.sql"
	OutlineFile = "outline.json"
	ContextFile = "context.json"
	ConsentFile = "consents.json"
	WaiverFile  = "waivers.json" // decisions of a person, absent without any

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
	return file == ReviewMD || file == SourceFile || file == OutlineFile || file == ContextFile || file == WaiverFile || file == ConsentFile || file == samples.File || strings.HasPrefix(file, "results/") && strings.HasSuffix(file, ".json")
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
	Privacy       *Privacy            `json:"privacy,omitempty"`
	Evidence      map[string]Evidence `json:"evidence"`
}

type Workspace struct {
	Meta
	Object  inventory.Object
	Verdict triage.Item

	planHash string
	root     *os.Root
	seal     *sealed
}

func (w *Workspace) Close() error { return w.root.Close() }

// Draft is what `workspace init` writes for one object.
type Draft struct {
	Source, Outline, Context []byte
	SecretScan               secretscan.Report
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
			State: Pending, Reason: "no_target", Privacy: defaultPrivacyPtr(d.SecretScan), Evidence: map[string]Evidence{}}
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
	if w.ObjectDigest != digest {
		// Once init has fetched the new source, an old lint input must not
		// be mistaken for a request to initialize the workspace again.
		w.Evidence = map[string]Evidence{}
	}
	keepSamples := w.ObjectDigest == digest && w.ActiveSampleApproval() != nil
	if !keepSamples {
		// Real sample approvals bind to both the source digest and bound plan.
		// Drop stale or interrupted samples and force fresh approval.
		w.Privacy = defaultPrivacyPtr(d.SecretScan)
		if w.seal.Files[samples.File] != "" || w.SamplePending() {
			files[samples.File] = nil
		}
	} else {
		w.Privacy.SecretScan = normalizeScan(d.SecretScan)
	}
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
	w := &Workspace{root: root, planHash: r.PlanHash}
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
	if err == nil && w.seal.FormatVersion < 3 {
		// Legacy v1/v2 manifests carry no privacy block and no samples file.
		// Always derive secret_scan from source.sql instead of assuming clean.
		if w.Meta.Privacy != nil {
			err = artifact.ErrInvalid
		} else if src, readErr := w.Read(SourceFile); readErr != nil {
			err = artifact.ErrInvalid
		} else {
			quotedOff := false
			if o, ok := r.Inventory.Find(id); ok && o.Session != nil {
				quotedOff = !o.Session.QuotedIdentifier
			}
			scan := secretscan.Scan(string(src), secretscan.Options{
				Dialect:             r.Inventory.Source.Kind,
				QuotedIdentifierOff: quotedOff,
			})
			w.Meta.Privacy = defaultPrivacyPtr(scan)
		}
	}
	if err == nil {
		err = w.validatePrivacy()
	}
	if err != nil {
		root.Close()
		if errors.Is(err, ErrSensitivePermissions) {
			return nil, err
		}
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
	sensitive := w.Privacy != nil && w.Privacy.Sensitive
	data, err := readAgent(w.root, name, MaxTarget, sensitive)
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
	if in[InTests], err = w.testDigest(); err != nil {
		return nil, err
	}
	in[InWaivers] = w.seal.Files[WaiverFile]
	in[InConsents] = w.seal.Files[ConsentFile]
	if w.Evidence["approve"].Passed {
		in[InApproval] = w.seal.Files[ResultFile("approve")]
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
		if _, ok := w.Evidence["approve"]; ok {
			return Drafting, SourceChanged, nil
		}
		return Pending, SourceChanged, nil
	case w.SamplesStale():
		return Pending, PlanChanged, nil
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
	// A command checks Workable after Refresh. Preserve the recovery record
	// until init can remove the old approval and ciphertext together.
	if w.SamplePending() {
		return nil
	}
	return w.persist()
}

// Workable refuses objects that no stage may process.
func (w *Workspace) Workable() error {
	if NeedsInitReason(w.Reason) {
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

// encodeReport checks the exact bytes the workspace will have to read back
// before Record can change the evidence of this or any later stage.
func encodeReport(report any) ([]byte, error) {
	text, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(text) >= catalog.MaxBytes { // reserve the final newline
		return nil, ErrTooLarge
	}
	return append(text, '\n'), nil
}

// Record stores the outcome of a stage together with its report. Evidence of
// later stages is dropped unless this only repeats the recorded outcome.
func (w *Workspace) Record(name string, passed bool, in Inputs, report any) error {
	if w.SamplesStale() {
		return ErrStale
	}
	text, err := encodeReport(report)
	if err != nil {
		return err
	}
	s := stage(name)
	approved := w.Evidence["approve"].Passed
	old, ran := w.Evidence[name]
	same := ran && old.Passed == passed && s.changed(old, in) == ""
	if name == "approve" || name == "deploy" {
		same = same && w.seal.Files[ResultFile(name)] == artifact.SHA256(text)
	}
	files := map[string][]byte{ResultFile(name): text}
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
	if approved && !same && rank(s.State) < rank(Approved) {
		// A failed rerun could otherwise discard the approval and leave
		// earlier gates reusable. Rebuild all evidence after revocation.
		w.State, w.Reason, w.Evidence = Drafting, name+"_changed", map[string]Evidence{}
		return w.seal.commit(w.cleanupOrphanSample(files), w.Meta)
	}
	if w.State, w.Reason, err = w.current(in); err != nil {
		return err
	}
	return w.seal.commit(w.cleanupOrphanSample(files), w.Meta)
}

// Overlay returns the digests that the owned inputs would have after Derive.
func (d Draft) Overlay() Inputs {
	return Inputs{InSource: artifact.SHA256(d.Source), InOutline: artifact.SHA256(d.Outline), InContext: artifact.SHA256(d.Context)}
}

// Derive replaces the owned inputs with freshly computed ones. Unchanged
// files are not written.
func (w *Workspace) Derive(d Draft) error {
	if w.SamplesStale() {
		return ErrStale
	}
	if w.Privacy == nil {
		w.Privacy = defaultPrivacyPtr(d.SecretScan)
	} else {
		w.Privacy.SecretScan = normalizeScan(d.SecretScan)
	}
	files := w.cleanupOrphanSample(map[string][]byte{SourceFile: d.Source, OutlineFile: d.Outline, ContextFile: d.Context})
	return w.seal.commit(files, w.Meta)
}
