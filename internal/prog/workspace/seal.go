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

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
)

// FormatVersion covers both manifests, the file layout and the states.
const FormatVersion = 1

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
	Hash          string            `json:"manifest_hash"`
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

// open checks the manifest and every owned file. A second try covers another
// dbark process that is between two writes.
func open(root *os.Root, name, kind string, owned func(string) bool, data any) (*sealed, error) {
	s, err := openOnce(root, name, kind, owned, data)
	if err != nil {
		s, err = openOnce(root, name, kind, owned, data)
	}
	return s, err
}

func openOnce(root *os.Root, name, kind string, owned func(string) bool, data any) (*sealed, error) {
	text, err := artifact.ReadPrivateAt(root, name, catalog.MaxBytes)
	s := &sealed{root: root, name: name}
	if err != nil || artifact.Decode(text, &s.manifest) != nil || s.FormatVersion != FormatVersion || s.Kind != kind || s.Files == nil {
		return nil, artifact.ErrInvalid
	}
	if sum, err := s.sum(); err != nil || sum != s.Hash || artifact.Decode(s.Data, data) != nil {
		return nil, artifact.ErrInvalid
	}
	// The hash ignores layout. The file itself may not change either.
	if exact, err := s.encode(); err != nil || string(exact) != string(text) {
		return nil, artifact.ErrInvalid
	}
	for file := range s.Files {
		if !owned(file) {
			return nil, artifact.ErrInvalid
		}
	}
	s.recovered = len(s.Pending) > 0
	for file, sum := range s.Pending {
		got, err := s.digest(file)
		if err != nil || !owned(file) || got != sum && got != s.Files[file] {
			return nil, artifact.ErrInvalid
		}
		if got == "" {
			delete(s.Files, file)
		} else {
			s.Files[file] = got
		}
	}
	for file, sum := range s.Files {
		if got, err := s.digest(file); err != nil || got != sum {
			return nil, artifact.ErrInvalid
		}
	}
	return s, s.noStrangers(owned)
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
var reservedNames = []string{RootFile, MetaFile, InventoryFile, TriageFile, ExclusionFile, PlanFile, DDLFile, ProfileFile, "plan", "profile", "sandbox",
	SourceFile, OutlineFile, ContextFile, TargetFile, DispositionFile, NotesFile, ProvenanceFile, "tests", "results"}

// ownedDirs hold nothing but files written by dbark.
var ownedDirs = []string{"results", "plan", "profile"}

// commit replaces, creates or removes (nil) owned files and then the manifest.
func (s *sealed) commit(files map[string][]byte, data any) error {
	next := s.manifest
	next.Files, next.Pending = maps.Clone(s.Files), map[string]string{}
	if next.Files == nil {
		next.Files = map[string]string{}
	}
	changed := map[string][]byte{}
	for file, text := range files {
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
		next.FormatVersion, next.Data = FormatVersion, text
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
	next.Pending, next.Data = nil, text
	return s.publish(&next)
}

func (s *sealed) publish(m *manifest) error {
	var err error
	if m.Hash, err = m.sum(); err != nil {
		return err
	}
	if m.Hash == s.Hash {
		return nil
	}
	text, err := m.encode()
	if err != nil {
		return err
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

// readAgent reads a file that the agent owns. Its mode may be anything, but
// it must be a plain file in the workspace itself.
func readAgent(root *os.Root, name string, limit int64) ([]byte, error) {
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
	if now, err := f.Stat(); err != nil || !os.SameFile(st, now) {
		return nil, artifact.ErrInvalid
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
