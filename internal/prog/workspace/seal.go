// Package workspace owns the files of a prog run. The agent may write the
// target SQL and its notes. Everything else belongs to dbark, is hashed in a
// manifest and is checked before every command.
//
// The hashes detect changes, they do not authenticate them: a process with
// the same account could rewrite a file together with its manifest. Commands
// that rely on evidence must compute it again from its inputs.
package workspace

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
)

// FormatVersion covers both manifests, the file layout and the states.
// Version 2 added the holder. Version 3 added privacy metadata and the
// controlled samples directory. Version 4 added approvals and deployment.
// Version 5 separates test sources and binds the read-only authorization.
// Version 6 seals individual operator decisions.
// Older manifests upgrade on the next write.
const FormatVersion = 6

const tempPrefix = ".dbark-"

// manifest lists the owned files of one directory. Pending is written before
// the files, so that a crash between two writes is not taken for tampering:
// each file then has its old or its announced content.
type manifest struct {
	FormatVersion int               `json:"format_version"`
	Kind          string            `json:"kind"`
	Files         map[string]string `json:"files"`
	Pending       map[string]string `json:"pending,omitempty"` // empty means removed
	Data          json.RawMessage   `json:"data"`
	// Holder only coordinates writers. It is left out of the hash, so no
	// evidence can ever depend on it.
	Holder *Holder `json:"holder,omitempty"`
	Hash   string  `json:"manifest_hash"`
}

func (m manifest) sum() (string, error) {
	m.Hash = ""
	// Decode canonical data, not the indentation of the file.
	var data any
	if json.Unmarshal(m.Data, &data) != nil {
		return "", artifact.ErrInvalid
	}
	return artifact.Hash(struct {
		Version        int
		Kind           string
		Files, Pending map[string]string
		Data           string
	}{m.FormatVersion, m.Kind, m.Files, m.Pending, compact(data)})
}

func (m manifest) encode() ([]byte, error) {
	text, err := json.MarshalIndent(m, "", "  ")
	return append(text, '\n'), err
}

func compact(v any) string {
	data, _ := json.Marshal(v) // v came from JSON. Map keys are sorted.
	return string(data)
}

type sealed struct {
	root *os.Root
	name string
	manifest
	recovered bool // the last writer stopped between two files
}

// open checks the manifest and every owned file. It needs no lock: a writer
// publishes the manifest before it touches a file, so a failed check counts
// only if the manifest is still the one that the check started from.
func open[T any](root *os.Root, name, kind string, owned func(string) bool, data *T) (*sealed, error) {
	var last []byte
	for range 100 {
		text, err := ReadOwned(root, name)
		if err != nil || last != nil && string(text) == string(last) {
			break
		}
		s, pending, err := openOnce(root, name, kind, owned, data, text)
		if err == nil {
			return s, nil
		}
		if last = text; pending {
			// A file may have been replaced in the middle of its check.
			last = nil
			time.Sleep(time.Millisecond)
		}
	}
	return nil, artifact.ErrInvalid
}

// ReadOwned reads a file that dbark replaces as a whole. It tries again,
// because another command can do that in the middle of the checks. The pause
// covers a slow unlink, during which the name leads to a file without links.
func ReadOwned(root *os.Root, name string) (text []byte, err error) {
	for i := range 20 {
		time.Sleep(time.Duration(i) * time.Millisecond)
		if text, err = artifact.ReadPrivateAt(root, name, catalog.MaxBytes); err == nil || errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	return text, err
}

func openOnce[T any](root *os.Root, name, kind string, owned func(string) bool, data *T, text []byte) (_ *sealed, pending bool, _ error) {
	s := &sealed{root: root, name: name}
	if artifact.Decode(text, &s.manifest) != nil || s.FormatVersion < 1 || s.FormatVersion > FormatVersion || s.FormatVersion < 6 && s.Files[ConsentFile] != "" || s.Kind != kind || s.Files == nil ||
		s.Holder != nil && (s.FormatVersion < 2 || name != MetaFile || !validClaimID(s.Holder.ClaimID)) {
		return nil, pending, artifact.ErrInvalid
	}
	pending = len(s.Pending) > 0
	var fresh T // an earlier try may have left its own keys in data
	if sum, err := s.sum(); err != nil || sum != s.Hash || artifact.Decode(s.Data, &fresh) != nil {
		return nil, pending, artifact.ErrInvalid
	}
	// The hash ignores layout. The file itself may not change either.
	if exact, err := s.encode(); err != nil || string(exact) != string(text) {
		return nil, pending, artifact.ErrInvalid
	}
	for file := range s.Files {
		if !owned(file) {
			return nil, pending, artifact.ErrInvalid
		}
	}
	s.recovered = len(s.Pending) > 0
	for file, sum := range s.Pending {
		got, err := s.digest(file)
		if err != nil || !owned(file) || got != sum && got != s.Files[file] {
			return nil, pending, artifact.ErrInvalid
		}
		if got == "" {
			delete(s.Files, file)
		} else {
			s.Files[file] = got
		}
	}
	for file, sum := range s.Files {
		if _, ok := s.Pending[file]; ok {
			continue // it may change again while the writer goes on
		}
		if got, err := s.digest(file); err != nil || got != sum {
			return nil, pending, artifact.ErrInvalid
		}
	}
	if err := s.noStrangers(owned); err != nil {
		return nil, pending, err
	}
	*data = fresh
	return s, pending, nil
}

// digest is empty for a missing file.
func (s *sealed) digest(file string) (string, error) {
	data, err := s.read(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return artifact.SHA256(data), nil
}

func (s *sealed) read(file string) ([]byte, error) {
	if dir := path.Dir(file); dir != "." {
		st, err := s.root.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() { // a symlink to a directory is not one
			return nil, artifact.ErrInvalid
		}
	}
	return artifact.ReadPrivateAt(s.root, file, catalog.MaxBytes)
}

// noStrangers refuses unlisted files where dbark owns the name. On a file
// system that ignores case, Meta.json and meta.json are the same file.
func (s *sealed) noStrangers(owned func(string) bool) error {
	dirs := map[string]bool{".": true}
	for file := range s.Files {
		dirs[path.Dir(file)] = true
	}
	for _, dir := range ownedDirs {
		dirs[dir] = true
	}
	for dir := range dirs {
		f, err := s.root.Open(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return artifact.ErrInvalid
		}
		entries, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			return artifact.ErrInvalid
		}
		for _, e := range entries {
			file := path.Join(dir, e.Name())
			if _, ok := s.Pending[file]; ok {
				continue
			}
			if dir != "." {
				if _, ok := s.Files[file]; !ok {
					return artifact.ErrInvalid
				}
				continue
			}
			if strings.HasPrefix(e.Name(), tempPrefix) || file == s.name {
				continue
			}
			known := slices.Collect(maps.Keys(s.Files))
			for _, name := range append(append(known, s.name), reservedNames...) {
				if strings.EqualFold(name, file) && name != file {
					return artifact.ErrInvalid
				}
			}
			if _, ok := s.Files[file]; !ok && owned(file) {
				return artifact.ErrInvalid // an owned file that dbark did not write
			}
		}
	}
	return nil
}

// reservedNames must keep their spelling in every directory.
var reservedNames = []string{RootFile, BundleFile, ReportFile, MetaFile, InventoryFile, TriageFile, ExclusionFile, PlanFile, DDLFile, ProfileFile, "plan", "profile", "sandbox", "twin",
	SourceFile, OutlineFile, ContextFile, WaiverFile, ConsentFile, TargetFile, DispositionFile, NotesFile, ProvenanceFile, "tests", "results", "samples"}

// ownedDirs hold nothing but files written by dbark.
var ownedDirs = []string{"results", "plan", "profile", "samples"}

// commit replaces, creates or removes (nil) owned files and then the manifest.
func (s *sealed) commit(files map[string][]byte, data any) error {
	next := s.manifest
	next.Files, next.Pending = maps.Clone(s.Files), map[string]string{}
	if next.Files == nil {
		next.Files = map[string]string{}
	}
	changed := map[string][]byte{}
	for file, text := range files {
		// Never publish a pending change that read cannot open again.
		if len(text) > catalog.MaxBytes {
			return ErrTooLarge
		}
		sum := ""
		if text != nil {
			sum = artifact.SHA256(text)
		}
		if sum != next.Files[file] {
			changed[file], next.Pending[file] = text, sum
		}
	}
	text, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if s.Hash == "" { // a new directory has no older state to describe
		next.Data = text
	}
	if len(changed) > 0 {
		// The data keeps describing the old files until all are written.
		if err := s.publish(&next); err != nil {
			return err
		}
		for _, file := range slices.Sorted(maps.Keys(changed)) {
			if changed[file] == nil {
				if err := s.root.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				delete(next.Files, file)
				continue
			}
			if err := replace(s.root, file, changed[file]); err != nil {
				return err
			}
			next.Files[file] = next.Pending[file]
		}
	}
	// Pending still describes the previous metadata. Upgrade its format
	// only when publishing the new metadata, so a crash remains readable.
	next.FormatVersion, next.Pending, next.Data = FormatVersion, nil, text
	return s.publish(&next)
}

func (s *sealed) publish(m *manifest) error {
	var err error
	if m.Hash, err = m.sum(); err != nil {
		return err
	}
	if m.Hash == s.Hash && m.Holder == s.Holder {
		return nil
	}
	text, err := m.encode()
	if err != nil {
		return err
	}
	if len(text) > catalog.MaxBytes {
		return ErrTooLarge
	}
	if err := replace(s.root, s.name, text); err != nil {
		return err
	}
	s.manifest = *m
	s.Files, s.Pending = maps.Clone(m.Files), maps.Clone(m.Pending)
	return nil
}

// replace never follows a link at the destination. Renaming replaces it.
func replace(root *os.Root, file string, data []byte) error {
	if dir := path.Dir(file); dir != "." {
		if err := root.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if st, err := root.Lstat(dir); err != nil || !st.IsDir() {
			return artifact.ErrInvalid
		}
	}
	temp := tempPrefix + rand.Text()
	if err := artifact.WriteNewAt(root, temp, data); err != nil {
		return err
	}
	if err := root.Rename(temp, file); err != nil {
		return errors.Join(err, root.Remove(temp))
	}
	return artifact.SyncDirectory(root)
}

// readAgent reads a file that the agent owns. In a sensitive workspace it
// also enforces restricted owner-only permissions. Editors often save by
// renaming, so a file that was just replaced is looked at again.
func readAgent(root *os.Root, name string, limit int64, restricted bool) (data []byte, err error) {
	for range 20 {
		if data, err = readAgentOnce(root, name, limit, restricted); !errors.Is(err, errReplaced) {
			return data, err
		}
	}
	return nil, artifact.ErrInvalid
}

var errReplaced = errors.New("file was replaced while it was opened")

func readAgentOnce(root *os.Root, name string, limit int64, restricted bool) ([]byte, error) {
	st, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, artifact.ErrInvalid
	}
	if st.Size() > limit {
		return nil, ErrTooLarge
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil || !os.SameFile(st, now) {
		return nil, errReplaced
	}
	if restricted && !artifact.Restricted(f, now) {
		return nil, errors.Join(artifact.ErrInvalid, ErrSensitivePermissions)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = ErrTooLarge
	}
	return data, err
}

var ErrTooLarge = errors.New("workspace file exceeds its size limit")

// ReplaceFile writes one file of a pinned directory atomically, for packages
// that keep self-hashed records next to the workspaces.
func ReplaceFile(root *os.Root, name string, data []byte) error { return replace(root, name, data) }
