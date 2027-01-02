// Package triage decides who may handle each program object. The verdict is
// a pure function of the inventory and the human exclusions, so a stored
// result is checked by computing it again.
package triage

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

const (
	FormatVersion = 1
	// Rules changes with the verdict of any unchanged object.
	Rules = "prog_triage_v2"
	// ExclusionVersion covers prog-exclusions.json.
	ExclusionVersion = 1
)

type Verdict string

const (
	Eligible   Verdict = "agent_eligible"
	ManualOnly Verdict = "manual_only"
	Blocked    Verdict = "blocked"
	Excluded   Verdict = "excluded"
)

type Item struct {
	StableID      string   `json:"stable_id"`
	QualifiedName string   `json:"qualified_name"`
	Kind          string   `json:"kind"`
	Verdict       Verdict  `json:"verdict"`
	Reasons       []string `json:"reasons"`
	// Needs lists program objects that must be finished first.
	Needs []string `json:"needs"`
	// Order groups objects into waves: everything an object needs is in an
	// earlier wave. It is -1 inside or behind a dependency cycle.
	Order int `json:"order"`
	// Disagreements names references that only the catalog or only the
	// definition shows.
	Disagreements []Disagreement `json:"dependency_disagreements,omitempty"`
}

type Disagreement struct {
	Name     string `json:"name"`
	OnlyIn   string `json:"only_in"` // catalog or definition
	StableID string `json:"stable_id,omitempty"`
}

type Triage struct {
	FormatVersion int            `json:"format_version"`
	Rules         string         `json:"rules"`
	Status        string         `json:"status"`
	InventoryHash string         `json:"inventory_hash"`
	Complete      bool           `json:"inventory_complete"`
	Gaps          []catalog.Gap  `json:"permission_gaps"`
	Counts        map[string]int `json:"counts"`
	Items         []Item         `json:"items"`
	TriageHash    string         `json:"triage_hash"`
}

// Exclusion is a human decision about exactly one version of an object.
type Exclusion struct {
	StableID     string    `json:"stable_id"`
	ObjectDigest string    `json:"object_digest"`
	Reason       string    `json:"reason"`
	MoveToApp    string    `json:"move_to_app,omitempty"`
	ConfirmedAt  time.Time `json:"confirmed_at"`
}

type Exclusions struct {
	FormatVersion int         `json:"format_version"`
	Items         []Exclusion `json:"items"`
}

var blocking = []string{"clr", "clr_method", "extended_procedure", "cross_database", "linked_server"}

var manual = []string{
	"dynamic_sql", "transaction_control", "multiple_result_sets", "session_state", "session_option", "session_identity",
	"table_valued_parameter", "cursor_parameter", "numbered_procedure", "system_object", "synonym", "execute_as", "native_compilation",
	"ddl", "permission", "security_context", "service_broker", "bulk_load", "administrative", "waitfor", "goto", "unresolved_call", "event_data", "text_pointer",
}

// own judges an object without its dependencies.
func own(o inventory.Object) (Verdict, []string) {
	var stop, human []string
	switch o.Kind {
	case inventory.CLR:
		stop = append(stop, "clr")
	case inventory.ExtendedProcedure:
		stop = append(stop, "extended_procedure")
	case inventory.DDLTrigger:
		human = append(human, "ddl_trigger")
	case inventory.Synonym, inventory.AgentJob:
		human = append(human, "record_only")
	}
	switch o.Definition.State {
	case inventory.Encrypted:
		stop = append(stop, "encrypted_definition")
	case inventory.NotVisible:
		stop = append(stop, "definition_not_visible")
	}
	for _, d := range o.Dependencies {
		switch d.State {
		case inventory.Missing:
			stop = append(stop, "dependency_missing")
		case inventory.Ambiguous:
			human = append(human, "dependency_ambiguous")
		}
		if d.Disagrees() {
			human = append(human, "dependency_disagreement")
		}
	}
	for _, code := range o.Fingerprint.Features {
		if slices.Contains(blocking, code) {
			stop = append(stop, code)
		} else if slices.Contains(manual, code) {
			human = append(human, code)
		}
	}
	if !o.Fingerprint.Complete && o.Definition.State == inventory.Readable {
		// Something in the text was not understood. It could be anything.
		human = append(human, "outline_partial")
	}
	if len(stop) > 0 {
		return Blocked, append(stop, human...)
	}
	if len(human) > 0 {
		return ManualOnly, human
	}
	return Eligible, nil
}

// Build never excludes an object on its own. Exclusions come from Confirm.
func Build(inv inventory.Inventory, ex Exclusions) (Triage, error) {
	t := Triage{FormatVersion: FormatVersion, Rules: Rules, Status: "prog_triaged", InventoryHash: inv.InventoryHash, Complete: inv.Complete,
		Gaps: inv.Gaps, Counts: map[string]int{}, Items: []Item{}}
	index := map[string]int{}
	for _, o := range inv.Objects {
		item := Item{StableID: o.StableID, QualifiedName: o.QualifiedName, Kind: o.Kind, Needs: []string{}}
		item.Verdict, item.Reasons = own(o)
		for _, d := range inv.RuntimeDependencies(o) {
			if d.Disagrees() {
				x := Disagreement{Name: d.Name, OnlyIn: "definition", StableID: d.StableID}
				if d.Catalog {
					x.OnlyIn = "catalog"
				}
				if d.Schema != "" {
					x.Name = d.Schema + "." + d.Name
				}
				item.Disagreements = append(item.Disagreements, x)
			}
			if d.StableID != "" && d.StableID != o.StableID && !slices.Contains(item.Needs, d.StableID) {
				if _, ok := inv.Find(d.StableID); ok {
					item.Needs = append(item.Needs, d.StableID)
				} else if programKind(d.Kind) {
					item.block("dependency_out_of_scope")
				}
			}
		}
		slices.Sort(item.Needs)
		for _, e := range ex.Items {
			if e.StableID != o.StableID {
				continue
			}
			digest, err := o.Digest()
			if err != nil {
				return Triage{}, err
			}
			if digest != e.ObjectDigest {
				item.Reasons = append(item.Reasons, "exclusion_outdated")
				continue
			}
			item.Verdict, item.Reasons = Excluded, []string{"excluded_by_operator"}
			if e.MoveToApp != "" {
				item.Reasons = []string{"move_to_app"}
			}
		}
		index[o.StableID] = len(t.Items)
		t.Items = append(t.Items, item)
	}
	t.order(index)
	t.propagate(index)
	for i := range t.Items {
		item := &t.Items[i]
		slices.Sort(item.Reasons)
		if item.Reasons = slices.Compact(item.Reasons); item.Reasons == nil {
			item.Reasons = []string{}
		}
		t.Counts[string(item.Verdict)]++
	}
	var err error
	t.TriageHash, err = artifact.Hash(struct {
		Version          int
		Rules, Inventory string
		Items            []Item
	}{FormatVersion, Rules, t.InventoryHash, t.Items})
	return t, err
}

// programKind recognizes native kinds that prog has to migrate itself.
// Tables, views and sequences belong to the data migration plan.
func programKind(kind string) bool {
	return strings.Contains(kind, "procedure") || strings.Contains(kind, "function") || strings.Contains(kind, "trigger")
}

func (i *Item) block(reason string) {
	if i.Verdict != Excluded {
		i.Verdict = Blocked
	}
	i.Reasons = append(i.Reasons, reason)
}

// order assigns waves by repeatedly removing objects without open needs.
func (t *Triage) order(index map[string]int) {
	for i := range t.Items {
		t.Items[i].Order = -1
	}
	for wave := 0; ; wave++ {
		var ready []int
		for i, item := range t.Items {
			if item.Order < 0 && !slices.ContainsFunc(item.Needs, func(id string) bool { return t.Items[index[id]].Order < 0 }) {
				ready = append(ready, i)
			}
		}
		if len(ready) == 0 {
			return
		}
		for _, i := range ready {
			t.Items[i].Order = wave
		}
	}
}

// propagate makes the consequences of a needed object visible. Whatever is
// not migrated, for any reason, cannot be called on the target.
func (t *Triage) propagate(index map[string]int) {
	for changed := true; changed; {
		changed = false
		for i := range t.Items {
			item := &t.Items[i]
			if item.Verdict == Excluded || slices.Contains(item.Reasons, "dependency_blocked") || slices.Contains(item.Reasons, "dependency_excluded") {
				continue
			}
			for _, id := range item.Needs {
				switch t.Items[index[id]].Verdict {
				case Blocked:
					item.block("dependency_blocked")
					changed = true
				case Excluded:
					item.block("dependency_excluded")
					changed = true
				default:
					continue
				}
				break
			}
		}
	}
	for i := range t.Items {
		item := &t.Items[i]
		if item.Order < 0 && item.Verdict != Excluded {
			if item.Reasons = append(item.Reasons, "dependency_cycle"); item.Verdict == Eligible {
				item.Verdict = ManualOnly
			}
		}
	}
}

func (t Triage) Find(id string) (Item, bool) {
	i := slices.IndexFunc(t.Items, func(i Item) bool { return i.StableID == id })
	if i < 0 {
		return Item{}, false
	}
	return t.Items[i], true
}

func (t Triage) Encode() ([]byte, error) { return encode(t) }

func (e Exclusions) Encode() ([]byte, error) { return encode(e) }

func encode(v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	return append(data, '\n'), err
}

// Check proves that data is what the inventory and exclusions lead to.
func Check(data []byte, inv inventory.Inventory, ex Exclusions) (Triage, error) {
	want, err := Build(inv, ex)
	if err != nil {
		return Triage{}, err
	}
	text, err := want.Encode()
	if err != nil || string(text) != string(data) {
		return Triage{}, artifact.ErrInvalid
	}
	return want, nil
}

func DecodeExclusions(data []byte) (Exclusions, error) {
	var e Exclusions
	if artifact.Decode(data, &e) != nil || e.FormatVersion != ExclusionVersion {
		return Exclusions{}, artifact.ErrInvalid
	}
	for i, x := range e.Items {
		if x.StableID == "" || x.ObjectDigest == "" || x.Reason == "" || x.ConfirmedAt.IsZero() || i > 0 && e.Items[i-1].StableID >= x.StableID {
			return Exclusions{}, artifact.ErrInvalid
		}
	}
	return e, nil
}

// Add records a confirmed decision and replaces an older one for the object.
func (e *Exclusions) Add(o inventory.Object, reason, app string, now time.Time) error {
	digest, err := o.Digest()
	if err != nil {
		return err
	}
	e.FormatVersion = ExclusionVersion
	e.Items = slices.DeleteFunc(slices.Clone(e.Items), func(x Exclusion) bool { return x.StableID == o.StableID })
	e.Items = append(e.Items, Exclusion{o.StableID, digest, reason, app, now.UTC().Truncate(time.Second)})
	slices.SortFunc(e.Items, func(a, b Exclusion) int { return strings.Compare(a.StableID, b.StableID) })
	return nil
}
