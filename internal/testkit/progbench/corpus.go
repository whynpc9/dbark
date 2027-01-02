// Package progbench keeps the public challenge separate from the trusted
// answers and scores. It never executes commands supplied by a participant.
package progbench

import (
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/secretscan"
)

const FormatVersion = 1

type Manifest struct {
	FormatVersion int    `json:"format_version"`
	Version       int    `json:"corpus_version"`
	Route         string `json:"route"`
	ProfileID     string `json:"profile_id"`
	Tasks         []Task `json:"tasks"`
}

type Task struct {
	ID         string `json:"id"`
	Object     string `json:"object"`
	Kind       string `json:"kind"`
	Difficulty string `json:"difficulty"`
	Table      string `json:"trigger_table,omitempty"`
	Function   string `json:"trigger_function,omitempty"`
}

var (
	id        = regexp.MustCompile("^[a-z][a-z0-9-]{0,62}$")
	digest    = regexp.MustCompile("^[0-9a-f]{64}$")
	route     = regexp.MustCompile("^(tsql|plpgsql)-to-(dm8|kingbase|obmysql)$")
	qualified = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*\.[A-Za-z_][A-Za-z_0-9]*$`)
	testFile  = regexp.MustCompile(`^tests/[A-Za-z0-9][A-Za-z0-9_-]{0,99}\.yaml$`)
)

func ParseManifest(raw []byte) (Manifest, error) {
	var m Manifest
	if artifact.Decode(raw, &m) != nil || m.FormatVersion != FormatVersion || m.Version < 1 ||
		!route.MatchString(m.Route) || !digest.MatchString(m.ProfileID) || len(m.Tasks) == 0 {
		return Manifest{}, artifact.ErrInvalid
	}
	pg := strings.HasPrefix(m.Route, "plpgsql-")
	ids, objects := map[string]bool{}, map[string]bool{}
	for _, t := range m.Tasks {
		key := t.Object + "@" + t.Table
		name, signature, signed := strings.Cut(t.Object, "(")
		if signed && (!pg || t.Kind == "trigger" || !strings.HasSuffix(signature, ")") || strings.ContainsAny(signature, "\r\n\x00")) {
			return Manifest{}, artifact.ErrInvalid
		}
		if !id.MatchString(t.ID) || ids[t.ID] || objects[key] || !qualified.MatchString(name) ||
			!slices.Contains([]string{"function", "procedure", "trigger"}, t.Kind) ||
			!slices.Contains([]string{"easy", "medium", "hard"}, t.Difficulty) {
			return Manifest{}, artifact.ErrInvalid
		}
		if t.Kind == "trigger" {
			// A trigger function takes no declared arguments. The parentheses
			// distinguish the signature from the display-only qualified name.
			if !qualified.MatchString(t.Table) || pg != (t.Function != "") ||
				pg && (!strings.HasSuffix(t.Function, "()") || !qualified.MatchString(strings.TrimSuffix(t.Function, "()"))) {
				return Manifest{}, artifact.ErrInvalid
			}
		} else if t.Table != "" || t.Function != "" {
			return Manifest{}, artifact.ErrInvalid
		}
		ids[t.ID], objects[key] = true, true
	}
	return m, nil
}

// Binding is the resolved catalog identity, not a participant's claim.
// For PostgreSQL, resolve Function by signature, independently of the two
// edges read from the trigger. Names alone cannot identify a trigger.
type Binding struct {
	StableID   string `json:"stable_id"`
	TableID    string `json:"table_id,omitempty"`
	FunctionID string `json:"function_id,omitempty"`
}

func (t Task) Match(b Binding, tableID, functionID string) bool {
	if b.TableID != tableID || b.FunctionID != functionID {
		return false
	}
	if t.Kind != "trigger" {
		return digest.MatchString(b.StableID) && tableID == "" && functionID == ""
	}
	return b.trigger(t.Function != "")
}

func (b Binding) trigger(separate bool) bool {
	if !digest.MatchString(b.StableID) || !digest.MatchString(b.TableID) || b.TableID == b.StableID {
		return false
	}
	if !separate {
		return b.FunctionID == ""
	}
	return digest.MatchString(b.FunctionID) && b.FunctionID != b.StableID && b.FunctionID != b.TableID
}

// Entry.Name is schema + "." + Object.Name, including the catalog identity
// arguments for PostgreSQL routines. QualifiedName is for display only.
type Entry struct {
	Name, Kind string
	Binding
}

// Resolve joins a trigger to its host and, on PostgreSQL, its independently
// inventoried function. A bare routine name can match only one signature.
func (t Task) Resolve(entries []Entry) (Binding, error) {
	var b Binding
	var tableID, functionID string
	ids := map[string]bool{}
	for _, e := range entries {
		if ids[e.StableID] || !digest.MatchString(e.StableID) {
			return Binding{}, artifact.ErrInvalid
		}
		ids[e.StableID] = true
		switch {
		case e.Kind == "table" && e.Name == t.Table:
			if tableID != "" {
				return Binding{}, artifact.ErrInvalid
			}
			tableID = e.StableID
		case e.Kind == "trigger_function" && e.Name == t.Function:
			if functionID != "" {
				return Binding{}, artifact.ErrInvalid
			}
			functionID = e.StableID
		}
	}
	for _, e := range entries {
		if e.Kind != t.Kind || t.Kind == "trigger" && e.TableID != tableID {
			continue
		}
		name, _, _ := strings.Cut(e.Name, "(")
		if e.Name != t.Object && name != t.Object {
			continue
		}
		if b.StableID != "" {
			return Binding{}, artifact.ErrInvalid
		}
		b = e.Binding
	}
	if !t.Match(b, tableID, functionID) {
		return Binding{}, artifact.ErrInvalid
	}
	return b, nil
}

// A trigger's source structure and target structure are independent.
// KingbaseES in PG mode always needs the second target object.
func (m Manifest) NeedsTargetFunction(t Task) bool {
	return t.Kind == "trigger" && strings.HasSuffix(m.Route, "-to-kingbase")
}

// Files are snapshots. The digest covers relative paths as well as bytes.
type Files map[string][]byte

func (f Files) Hash() string {
	hashes := map[string]string{}
	for name, data := range f {
		hashes[name] = artifact.SHA256(data)
	}
	h, _ := artifact.Hash(hashes)
	return h
}

func (f Files) Below(prefix string) Files {
	sub := Files{}
	for name, b := range f {
		if rest, ok := strings.CutPrefix(name, prefix+"/"); ok {
			sub[rest] = b
		}
	}
	return sub
}

type Corpus struct {
	Manifest
	Files Files
}

// Load reads checked-in, operator-controlled inputs. Schema files are
// executed only on disposable fixtures. Never pass a submission directory.
func Load(dir string) (Corpus, error) {
	files := Files{}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Corpus{}, err
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			return nil
		}
		if !e.Type().IsRegular() {
			return artifact.ErrInvalid
		}
		data, err := root.ReadFile(name)
		if err != nil || len(data) == 0 || !utf8.Valid(data) {
			return artifact.ErrInvalid
		}
		files[name] = data
		return nil
	})
	if err != nil {
		return Corpus{}, err
	}
	m, err := ParseManifest(files["manifest.json"])
	if err != nil {
		return Corpus{}, err
	}
	for _, task := range m.Tasks {
		f := files.Below(task.ID)
		required := []string{"source.sql", "task.md", "reference/target.sql"}
		for name, needed := range map[string]bool{
			"trigger_function/source.sql":           task.Function != "",
			"reference/trigger_function/target.sql": m.NeedsTargetFunction(task),
		} {
			if (len(f[name]) > 0) != needed {
				return Corpus{}, artifact.ErrInvalid
			}
		}
		for _, name := range required {
			if len(f[name]) == 0 {
				return Corpus{}, artifact.ErrInvalid
			}
		}
		if len(f.Below("reference/tests")) == 0 {
			return Corpus{}, artifact.ErrInvalid
		}
		for name := range f.Below("reference/tests") {
			if !testFile.MatchString(path.Join("tests", name)) {
				return Corpus{}, artifact.ErrInvalid
			}
		}
		for _, prefix := range []string{"mutants", "trigger_function/mutants"} {
			for name := range f.Below(prefix) {
				if !strings.HasSuffix(name, ".sql") || !id.MatchString(strings.TrimSuffix(name, ".sql")) ||
					prefix != "mutants" && !m.NeedsTargetFunction(task) {
					return Corpus{}, artifact.ErrInvalid
				}
			}
		}
		for name, data := range f {
			if strings.HasPrefix(name, "trigger_function/") && name != "trigger_function/source.sql" && !strings.HasPrefix(name, "trigger_function/mutants/") ||
				strings.HasPrefix(name, "reference/trigger_function/") && name != "reference/trigger_function/target.sql" {
				return Corpus{}, artifact.ErrInvalid
			}
			if secretscan.Scan(string(data), secretscan.Options{File: name}).ReviewRequired {
				return Corpus{}, artifact.ErrInvalid
			}
		}
	}
	return Corpus{Manifest: m, Files: files}, nil
}

// Draft returns only files writable by a participant. In particular a
// reference directory can also contain an independent expected.json.
func (m Manifest) Draft(t Task, in Files) Files {
	out := Files{}
	for name, b := range in {
		switch name {
		case "target.sql", "notes.md", "provenance.json", "disposition.json":
			out[name] = b
		default:
			if testFile.MatchString(name) || m.NeedsTargetFunction(t) && name == "trigger_function/target.sql" {
				out[name] = b
			}
		}
	}
	return out
}

// Mutations changes just one target in the reference draft. The trigger
// owns the suite, even when only its target function changes.
func (c Corpus) Mutations(t Task) map[string]Files {
	f := c.Files.Below(t.ID)
	ref := c.Draft(t, f.Below("reference"))
	result := map[string]Files{}
	for _, prefix := range []string{"", "trigger_function/"} {
		if prefix != "" && !c.NeedsTargetFunction(t) {
			continue
		}
		for name, sql := range f.Below(prefix + "mutants") {
			wrong := maps.Clone(ref)
			wrong[prefix+"target.sql"] = sql
			result[prefix+name] = wrong
		}
	}
	return result
}
