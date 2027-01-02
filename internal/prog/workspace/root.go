package workspace

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/triage"
)

// Files at the top of the prog directory.
const (
	BundleFile    = "prog-plan.json"
	ReportFile    = "prog-report.json"
	RootFile      = "prog.json"
	InventoryFile = "prog-inventory.json"
	TriageFile    = "prog-triage.json"
	ExclusionFile = "prog-exclusions.json"
	PlanFile      = "plan/plan.json"
	DDLFile       = "plan/ddl.sql"
	ProfileFile   = "profile/profile.json"
	// SandboxDir holds the registration of the sandbox and of every object
	// that prog created in it.
	SandboxDir = "sandbox"
	// TwinDir holds the registration of the source twin.
	TwinDir = "twin"
)

var profileFiles = []string{ProfileFile, "profile/evidence.json", "profile/functions.json"}

func rootOwned(file string) bool {
	return slices.Contains([]string{InventoryFile, TriageFile, ExclusionFile, PlanFile, DDLFile, BundleFile, ReportFile}, file) || slices.Contains(profileFiles, file)
}

var (
	ErrNotInspected = errors.New("no prog directory here. Run prog inspect first")
	ErrNotTriaged   = errors.New("the inventory is not triaged. Run prog triage first")
	ErrNotBound     = errors.New("no plan is bound. Run prog workspace init first")
	ErrNoWorkspace  = errors.New("the object has no workspace. Run prog workspace init first")
	ErrStale        = errors.New("the source object or bound plan changed after this workspace was made. Run prog workspace init again")
	ErrAmbiguous    = errors.New("the name matches no object or more than one. Use the stable_id")
)

type rootData struct {
	RunID     string         `json:"run_id"`
	Source    catalog.Source `json:"source"`
	PlanHash  string         `json:"plan_hash,omitempty"`
	ProfileID string         `json:"profile_id,omitempty"`
}

// Root is a checked prog directory. Opening it verifies every owned file.
type Root struct {
	Dir        string
	RunID      string
	Inventory  inventory.Inventory
	Exclusions triage.Exclusions
	Triage     *triage.Triage // nil until prog triage ran on this inventory
	PlanHash   string
	ProfileID  string

	root *os.Root
	seal *sealed
	data rootData
}

func (r *Root) Close() error { return r.root.Close() }

// FS is the pinned directory. Packages that keep their own records in a
// subdirectory use it instead of opening the path again.
func (r *Root) FS() *os.Root { return r.root }

// Open checks an existing prog directory.
func Open(dir string) (*Root, error) {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotInspected
	}
	root, err := artifact.PrivateRoot(dir, false)
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	r := &Root{Dir: dir, root: root}
	if _, err := root.Lstat(RootFile); errors.Is(err, os.ErrNotExist) {
		root.Close()
		return nil, ErrNotInspected
	}
	if err := r.load(); err != nil {
		root.Close()
		return nil, artifact.ErrInvalid
	}
	return r, nil
}

func (r *Root) load() error {
	var err error
	if r.seal, err = open(r.root, RootFile, "prog_root", rootOwned, &r.data); err != nil {
		return err
	}
	r.RunID, r.PlanHash, r.ProfileID = r.data.RunID, r.data.PlanHash, r.data.ProfileID
	text, err := r.seal.read(InventoryFile)
	if err != nil {
		return err
	}
	if r.Inventory, err = inventory.Decode(text); err != nil || !sameSource(r.Inventory.Source, r.data.Source) || r.RunID == "" {
		return artifact.ErrInvalid
	}
	r.Exclusions = triage.Exclusions{FormatVersion: triage.ExclusionVersion, Items: []triage.Exclusion{}}
	if r.seal.Files[ExclusionFile] != "" {
		if text, err = r.seal.read(ExclusionFile); err != nil {
			return err
		}
		if r.Exclusions, err = triage.DecodeExclusions(text); err != nil {
			return err
		}
	}
	r.Triage = nil
	if r.seal.Files[TriageFile] != "" {
		if text, err = r.seal.read(TriageFile); err != nil {
			return err
		}
		t, err := triage.Check(text, r.Inventory, r.Exclusions)
		if err != nil && r.seal.recovered {
			// Only some of its inputs were replaced. The next triage or
			// inspect computes it again. Readers must not write here.
			return nil
		}
		if err != nil {
			return err
		}
		r.Triage = &t
	}
	return nil
}

func sameSource(a, b catalog.Source) bool {
	return a.Kind == b.Kind && a.ServerFingerprint == b.ServerFingerprint && a.Database == b.Database
}

// Publish stores a new inventory. An existing directory must belong to the
// same database. Its triage is dropped, exclusions stay and are matched
// against the new objects.
func Publish(dir string, inv inventory.Inventory) (*Root, error) {
	text, err := inv.Encode()
	if err != nil {
		return nil, err
	}
	r, err := Open(dir)
	if errors.Is(err, ErrNotInspected) {
		root, err := artifact.PrivateRoot(dir, true)
		if err != nil {
			return nil, artifact.ErrInvalid
		}
		id := make([]byte, 8)
		_, _ = rand.Read(id)
		r = &Root{Dir: dir, root: root, data: rootData{RunID: hex.EncodeToString(id), Source: inv.Source}}
		r.seal = &sealed{root: root, name: RootFile, manifest: manifest{FormatVersion: FormatVersion, Kind: "prog_root"}}
	} else if err != nil {
		return nil, err
	}
	if !sameSource(r.data.Source, inv.Source) {
		r.Close()
		return nil, artifact.ErrInvalid
	}
	r.data.Source = inv.Source
	files := map[string][]byte{InventoryFile: text}
	if r.Triage == nil || r.Inventory.InventoryHash != inv.InventoryHash {
		files[TriageFile] = nil
	}
	if err := errors.Join(r.seal.commit(files, r.data), r.load()); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// Triaged computes and stores the verdicts for the current inventory.
func (r *Root) Triaged() error { return r.judge(r.Exclusions) }

// Exclude stores one confirmed exclusion and everything that follows from it.
func (r *Root) Exclude(ex triage.Exclusions) error { return r.judge(ex) }

func (r *Root) judge(ex triage.Exclusions) error {
	t, err := triage.Build(r.Inventory, ex)
	if err != nil {
		return err
	}
	files := map[string][]byte{}
	if files[TriageFile], err = t.Encode(); err != nil {
		return err
	}
	if len(ex.Items) > 0 {
		if files[ExclusionFile], err = ex.Encode(); err != nil {
			return err
		}
	}
	if err := r.seal.commit(files, r.data); err != nil {
		return err
	}
	r.Exclusions, r.Triage = ex, &t
	return nil
}

// Bind copies the approved plan and its target profile into the directory.
// Later commands need neither the configuration nor the original files.
func (r *Root) Bind(planPath, expected, profilePath string) error {
	p, err := plan.Read(planPath, expected)
	if err != nil || !sameSource(p.Source, r.Inventory.Source) {
		return artifact.ErrInvalid
	}
	report, err := profile.Read(profilePath)
	if err != nil || report.Profile.ID == "" || report.Profile.ID != p.Target.ProfileID {
		return artifact.ErrInvalid
	}
	files := map[string][]byte{}
	copyFile := func(name, from string, required bool) error {
		text, err := artifact.ReadFile(from, catalog.MaxBytes)
		if errors.Is(err, os.ErrNotExist) && !required {
			files[name] = nil
			return nil
		}
		files[name] = text
		return err
	}
	err = errors.Join(copyFile(PlanFile, planPath, true), copyFile(DDLFile, filepath.Join(filepath.Dir(planPath), "ddl.sql"), true))
	for _, name := range profileFiles {
		from := filepath.Join(filepath.Dir(profilePath), path.Base(name))
		if name == ProfileFile {
			from = profilePath
		}
		err = errors.Join(err, copyFile(name, from, name == ProfileFile))
	}
	if err != nil {
		return err
	}
	r.data.PlanHash, r.data.ProfileID = expected, report.Profile.ID
	if err := r.seal.commit(files, r.data); err != nil {
		return err
	}
	r.PlanHash, r.ProfileID = expected, report.Profile.ID
	_, err = r.Plan() // the copies must stand on their own
	if err == nil {
		_, err = r.Profile()
	}
	return err
}

func (r *Root) Plan() (plan.Plan, error) {
	if r.PlanHash == "" {
		return plan.Plan{}, ErrNotBound
	}
	p, err := plan.Read(filepath.Join(r.Dir, PlanFile), r.PlanHash)
	if err != nil {
		return p, artifact.ErrInvalid
	}
	return p, nil
}

func (r *Root) Profile() (profile.Report, error) {
	if r.ProfileID == "" {
		return profile.Report{}, ErrNotBound
	}
	p, err := profile.Read(filepath.Join(r.Dir, ProfileFile))
	if err != nil || p.Profile.ID != r.ProfileID {
		return p, artifact.ErrInvalid
	}
	return p, nil
}

// Find accepts a stable_id, a unique prefix of at least eight digits, or a
// name as the source wrote it, such as dbo.fn or [dbo].[fn]. Only an id from
// the inventory is ever used as a path.
func (r *Root) Find(name string) (inventory.Object, error) {
	var found []inventory.Object
	prefix := len(name) >= 8 && len(name) <= 64 && strings.Trim(name, "0123456789abcdef") == ""
	for _, o := range r.Inventory.Objects {
		plain := o.Name
		if o.Schema != "" {
			plain = o.Schema + "." + o.Name
		}
		if prefix && strings.HasPrefix(o.StableID, name) || name == o.QualifiedName || name == plain {
			found = append(found, o)
		}
	}
	if len(found) != 1 {
		return inventory.Object{}, ErrAmbiguous
	}
	return found[0], nil
}

// Verdict requires a current triage.
func (r *Root) Verdict(id string) (triage.Item, error) {
	if r.Triage == nil {
		return triage.Item{}, ErrNotTriaged
	}
	item, ok := r.Triage.Find(id)
	if !ok {
		return triage.Item{}, artifact.ErrInvalid
	}
	return item, nil
}
