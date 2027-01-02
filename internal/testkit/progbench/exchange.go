package progbench

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/secretscan"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

const (
	maxFile     = workspace.MaxTarget
	maxBatch    = 64 << 20
	maxAttempts = 10
)

// Export creates a new owner-only tree. The agent gets a copy of this tree
// in an isolated environment, never a shell in the judge's checkout.
func Export(dir string, files Files) error {
	root, err := artifact.NewPrivateRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for name, b := range files {
		if !fs.ValidPath(name) || root.MkdirAll(path.Dir(name), 0700) != nil ||
			artifact.WriteNewAt(root, name, b) != nil {
			return artifact.ErrInvalid
		}
	}
	return nil
}

// ReadDrop snapshots an untrusted handoff once, before running any gate.
// Never follow links or accept devices, extra hard links or shared files.
func ReadDrop(dir string) (Files, error) {
	root, err := artifact.PrivateRoot(dir, false)
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	defer root.Close()
	out := Files{}
	left, n := maxBatch, 0
	err = fs.WalkDir(root.FS(), ".", func(name string, e fs.DirEntry, err error) error {
		n++
		if err != nil || n > 4096 || len(name) > 256 || strings.Count(name, "/") > 5 {
			return artifact.ErrInvalid
		}
		if e.IsDir() {
			info, err := e.Info()
			if err != nil || info.Mode().Perm()&0077 != 0 {
				return artifact.ErrInvalid
			}
			return nil
		}
		raw, err := artifact.ReadPrivateAt(root, name, maxFile)
		if err != nil || len(raw) > left || !utf8.Valid(raw) || secretscan.Scan(string(raw), secretscan.Options{}).ReviewRequired {
			return artifact.ErrInvalid
		}
		left -= len(raw)
		out[name] = raw
		return nil
	})
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	return out, nil
}

type Submissions map[string][]Files

// Split accepts complete numbered snapshots only. All judgments, including
// the human-intervention record, live outside this tree.
func (m Manifest) Split(files Files) (Submissions, error) {
	out := Submissions{}
	consumed := 0
	for _, t := range m.Tasks {
		dir := files.Below(t.ID + "/attempts")
		for i := 1; i <= maxAttempts; i++ {
			snapshot := dir.Below(fmt.Sprintf("%03d", i))
			if len(snapshot) == 0 {
				break
			}
			if len(snapshot) != len(m.Draft(t, snapshot)) || len(snapshot["target.sql"]) == 0 ||
				m.NeedsTargetFunction(t) && len(snapshot["trigger_function/target.sql"]) == 0 {
				return nil, artifact.ErrInvalid
			}
			// Reject batches that workspace.Tests would count as strangers
			// before their suite digests can diverge.
			tests, bytes := snapshot.Below("tests"), 0
			for _, raw := range tests {
				bytes += len(raw)
			}
			if len(tests) > 100 || bytes > 4<<20 {
				return nil, artifact.ErrInvalid
			}
			out[t.ID] = append(out[t.ID], snapshot)
			consumed += len(snapshot)
		}
	}
	if consumed != len(files) {
		return nil, artifact.ErrInvalid
	}
	return out, nil
}

// Freeze records every submission seen before public feedback is released.
// Later rounds can only append; earlier failed attempts cannot disappear.
func (s Submissions) Freeze(dir string) error {
	const name = "attempts.json"
	raw, err := artifact.ReadPrivate(dir, name, maxFile)
	known := map[string][]string{}
	if err == nil {
		if artifact.Decode(raw, &known) != nil {
			return artifact.ErrInvalid
		}
	} else if !os.IsNotExist(err) {
		return artifact.ErrInvalid
	}
	next := map[string][]string{}
	for id, attempts := range s {
		for _, a := range attempts {
			next[id] = append(next[id], a.Hash())
		}
	}
	for id, old := range known {
		if len(next[id]) < len(old) || !slices.Equal(old, next[id][:len(old)]) {
			return artifact.ErrInvalid
		}
	}
	return artifact.ReplaceJSON(filepath.Join(dir, name), next)
}

// Observer is supplied by the coordinator after the blind session. None of
// these statements can be inferred from target.sql or self-reported notes.
type Observer struct {
	FormatVersion int       `json:"format_version"`
	Agent         string    `json:"agent"`
	Model         string    `json:"model"`
	Run           string    `json:"run"`
	Isolated      bool      `json:"isolated"`
	SkillsLoaded  bool      `json:"skills_loaded"`
	InputHash     string    `json:"input_sha256"`
	Human         []string  `json:"human_interventions"`
	Requests      *[]string `json:"human_requests,omitempty"`
}

var label = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)

func (m Manifest) Observer(raw []byte, inputHash string) (Observer, error) {
	var obs Observer
	if artifact.Decode(raw, &obs) != nil || obs.FormatVersion != FormatVersion || !obs.Isolated || !obs.SkillsLoaded ||
		!digest.MatchString(inputHash) || obs.InputHash != inputHash {
		return Observer{}, artifact.ErrInvalid
	}
	for _, v := range []string{obs.Agent, obs.Model, obs.Run} {
		if !label.MatchString(v) || slices.Contains([]string{"none", "scripted", "reference", "unknown", "control"}, strings.ToLower(v)) {
			return Observer{}, artifact.ErrInvalid
		}
	}
	sets := [][]string{obs.Human}
	if obs.Requests != nil {
		sets = append(sets, *obs.Requests)
	}
	for _, ids := range sets {
		known := map[string]bool{}
		for _, t := range m.Tasks {
			known[t.ID] = true
		}
		for _, id := range ids {
			if !known[id] {
				return Observer{}, artifact.ErrInvalid
			}
			delete(known, id)
		}
	}
	return obs, nil
}

// Save writes a new receipt. A completed score is never overwritten.
func Save(file string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return artifact.WriteNew(file, append(raw, '\n'))
}
