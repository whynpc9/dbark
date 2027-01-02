// Package sandbox compiles agent SQL in an isolated account of the target
// server. It knows every object it created there and touches no other.
package sandbox

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/target/programs"
)

// RegistryVersion covers the registration and the object records.
const RegistryVersion = 3

const (
	registrationFile = workspace.SandboxDir + "/registration.json"
	objectsDir       = workspace.SandboxDir + "/objects"
)

// Identity is what the sandbox account itself can read about the server.
type Identity struct {
	Kind           string            `json:"kind"`
	ProductVersion string            `json:"product_version"`
	Mode           string            `json:"mode"`
	Database       string            `json:"database"`
	Permanent      string            `json:"permanent_identity"`
	Incarnation    string            `json:"incarnation"`
	Settings       map[string]string `json:"settings"`
	Namespace      string            `json:"namespace"`
}

// Equal compares every field, including the settings.
func (i Identity) Equal(other Identity) bool {
	a, errA := artifact.Hash(i)
	b, errB := artifact.Hash(other)
	return errA == nil && errB == nil && a == b
}

// Registration is the outcome of `prog sandbox init`: one server, one empty
// namespace, and a complete isolation check with the protected owners.
type Registration struct {
	FormatVersion int             `json:"format_version"`
	RunID         string          `json:"run_id"`
	ProfileID     string          `json:"profile_id"`
	Identity      Identity        `json:"identity"`
	Migration     string          `json:"migration_namespace"`
	Witness       programs.Object `json:"witness"`
	AdmittedAt    time.Time       `json:"admitted_at"`
	Hash          string          `json:"registration_hash"`
}

// Object kinds in the sandbox.
const (
	Table     = "table"
	Function  = "function"
	Procedure = "procedure"
)

// Record is written before its object is created, and removed after it is
// dropped. PhysicalID is zero until the server confirmed the object.
type Record struct {
	FormatVersion   int    `json:"format_version"`
	RunID           string `json:"run_id"`
	Sandbox         string `json:"registration_hash"`
	StableID        string `json:"stable_id"`
	Kind            string `json:"kind"`
	Name            string `json:"name"`
	SQLSHA256       string `json:"sql_sha256"`
	PhysicalID      int64  `json:"physical_id"`
	ViewFingerprint string `json:"view_fingerprint,omitempty"`
	Hash            string `json:"record_hash"`
}

func (o Record) supported() bool {
	if o.FormatVersion < 1 || o.FormatVersion > RegistryVersion || o.Kind != View && o.ViewFingerprint != "" {
		return false
	}
	switch o.Kind {
	case Table, Function:
		return true
	case Procedure:
		return o.FormatVersion >= 2
	case Trigger, View:
		return o.FormatVersion >= 3
	}
	return false
}

func (o Record) confirmed() bool {
	return o.PhysicalID > 0 && (o.Kind != View || o.ViewFingerprint != "")
}

func (r Registration) sum() string { r.Hash = ""; h, _ := artifact.Hash(r); return h }
func (r Record) sum() string       { r.Hash = ""; h, _ := artifact.Hash(r); return h }

// Registry keeps one file per object. Commands for different objects then
// never write the same file.
type Registry struct {
	Registration
	Objects map[string]Record // by stable_id
	root    *os.Root
}

var ErrNotAdmitted = errors.New("no sandbox is registered. Run prog sandbox init first")

// Load checks every record. A missing registration gives ErrNotAdmitted.
func Load(r *workspace.Root) (*Registry, error) {
	g := &Registry{Objects: map[string]Record{}, root: r.FS()}
	for _, dir := range []string{workspace.SandboxDir, objectsDir} {
		st, err := g.root.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			if dir == objectsDir {
				return nil, artifact.ErrInvalid
			}
			return nil, ErrNotAdmitted
		}
		if err != nil || !st.IsDir() {
			return nil, artifact.ErrInvalid
		}
	}
	if err := g.decode(registrationFile, &g.Registration); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotAdmitted
		}
		return nil, artifact.ErrInvalid
	}
	if g.FormatVersion < 1 || g.FormatVersion > RegistryVersion || g.Hash != g.sum() || g.RunID != r.RunID {
		return nil, artifact.ErrInvalid
	}
	f, err := g.root.Open(objectsDir)
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	for _, e := range entries {
		var o Record
		if err := g.decode(path.Join(objectsDir, e.Name()), &o); err != nil || !o.supported() || o.Hash != o.sum() ||
			o.RunID != r.RunID || o.Sandbox != g.Hash || e.Name() != o.StableID+".json" || o.Name == "" {
			if errors.Is(err, os.ErrNotExist) {
				continue // removed by another command since the listing
			}
			return nil, artifact.ErrInvalid
		}
		g.Objects[o.StableID] = o
	}
	return g, nil
}

func (g *Registry) decode(name string, v any) error {
	data, err := workspace.ReadOwned(g.root, name)
	if err != nil {
		return err
	}
	if artifact.Decode(data, v) != nil {
		return artifact.ErrInvalid
	}
	return nil
}

// Register stores an admitted sandbox. It fails while records of an older
// registration remain, because their objects would lose their owner.
func Register(r *workspace.Root, reg Registration) (*Registry, error) {
	old, err := Load(r)
	if err != nil && !errors.Is(err, ErrNotAdmitted) {
		return nil, err
	}
	if old != nil && len(old.Objects) > 0 {
		return nil, ErrInUse
	}
	reg.FormatVersion, reg.RunID = RegistryVersion, r.RunID
	reg.AdmittedAt = time.Now().UTC().Truncate(time.Second)
	reg.Hash = reg.sum()
	for _, dir := range []string{workspace.SandboxDir, objectsDir} {
		if err := r.FS().Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	if err := store(r.FS(), registrationFile, reg); err != nil {
		return nil, err
	}
	return Load(r)
}

var ErrInUse = errors.New("the registered sandbox still holds objects. Run prog sandbox cleanup first")

func store(root *os.Root, name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return workspace.ReplaceFile(root, name, append(data, '\n'))
}

func (g *Registry) put(o Record) (Record, error) {
	o.FormatVersion, o.RunID, o.Sandbox = RegistryVersion, g.RunID, g.Hash
	o.Hash = o.sum()
	if err := store(g.root, path.Join(objectsDir, o.StableID+".json"), o); err != nil {
		return o, err
	}
	g.Objects[o.StableID] = o
	return o, nil
}

func (g *Registry) forget(id string) error {
	if err := g.root.Remove(path.Join(objectsDir, id+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	delete(g.Objects, id)
	return nil
}

// Inputs are the digests that compile evidence depends on, without asking
// the server. They are empty while an object is missing or unconfirmed.
func (g *Registry) Inputs(c progctx.Context) workspace.Inputs {
	if g == nil {
		return workspace.Inputs{}
	}
	in := workspace.Inputs{workspace.InSandbox: g.Hash}
	if o, ok := g.Objects[c.StableID]; ok && o.PhysicalID != 0 {
		in[workspace.InObject] = o.Hash
	}
	list := []string{}
	add := func(id string) bool {
		o, ok := g.Objects[id]
		list = append(list, id+":"+o.Hash)
		return ok && o.confirmed()
	}
	complete := true
	if routineKind(c) == Procedure || routineKind(c) == Trigger {
		complete = add(g.TransactionTable().StableID)
	}
	for _, r := range c.Relations {
		complete = add(r.StableID) && complete
	}
	for _, r := range c.Routines {
		complete = add(r.StableID) && complete
	}
	if complete {
		slices.Sort(list)
		in[workspace.InDependencies] = artifact.SHA256([]byte(strings.Join(list, "\n")))
	}
	return in
}

// TestDependencies binds a test to the physical records behind the whole
// call graph. A compile only needs the direct records in Inputs. Follow
// the same inventory edges as progctx.Build without opening other workspaces
// or asking the server, so status and next can check the same evidence.
func (g *Registry) TestDependencies(root inventory.Object, inv inventory.Inventory) string {
	if g == nil {
		return ""
	}
	seen := map[string]bool{root.StableID: true}
	pending := []inventory.Object{root}
	var records []string
	for len(pending) > 0 {
		o := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, d := range inv.RuntimeDependencies(o) {
			id := d.StableID
			if !progctx.SandboxDependency(o.StableID, d) || seen[id] {
				continue
			}
			seen[id] = true
			r, ok := g.Objects[id]
			if !ok || !r.confirmed() {
				return ""
			}
			records = append(records, id+":"+r.Hash)
			if callee, ok := inv.Find(id); ok {
				pending = append(pending, callee)
			}
		}
	}
	slices.Sort(records)
	return artifact.SHA256([]byte(strings.Join(records, "\n")))
}
