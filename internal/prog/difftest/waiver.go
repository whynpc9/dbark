package difftest

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
)

// WaiverVersion covers waivers.json of a workspace.
const WaiverVersion = 1

const (
	WaiveBranch           = "uncovered_branch"
	WaiveNondeterministic = "nondeterministic_case"
)

// Waiver is a person's decision to accept something that the cases cannot
// show. It binds to both texts: another translation needs another decision.
type Waiver struct {
	Kind            string    `json:"kind"`
	Branch          string    `json:"branch_id,omitempty"`
	BranchIDVersion int       `json:"branch_id_version,omitempty"`
	Case            string    `json:"case,omitempty"`
	CaseSHA256      string    `json:"case_sha256,omitempty"`
	SourceSHA256    string    `json:"source_sha256"`
	TargetSHA256    string    `json:"target_sha256"`
	Reason          string    `json:"reason"`
	At              time.Time `json:"at"`
}

type WaiverFile struct {
	FormatVersion int      `json:"format_version"`
	StableID      string   `json:"stable_id"`
	Items         []Waiver `json:"items"`
}

// DecodeWaivers accepts no file, which is an empty list.
func DecodeWaivers(data []byte, id string) (WaiverFile, error) {
	f := WaiverFile{FormatVersion: WaiverVersion, StableID: id, Items: []Waiver{}}
	if data == nil {
		return f, nil
	}
	if artifact.Decode(data, &f) != nil || f.FormatVersion != WaiverVersion || f.StableID != id {
		return f, artifact.ErrInvalid
	}
	for _, w := range f.Items {
		if w.SourceSHA256 == "" || w.TargetSHA256 == "" || !reasonText(w.Reason) ||
			(w.Kind != WaiveBranch || w.Branch == "") && (w.Kind != WaiveNondeterministic || w.Case == "" || w.CaseSHA256 == "") {
			return f, artifact.ErrInvalid
		}
	}
	return f, nil
}

// Add replaces an older decision about the same thing.
func (f *WaiverFile) Add(w Waiver) ([]byte, error) {
	f.Items = slices.DeleteFunc(slices.Clone(f.Items), func(o Waiver) bool {
		return o.Kind == w.Kind && o.Branch == w.Branch && o.Case == w.Case
	})
	f.Items = append(f.Items, w)
	data, err := json.MarshalIndent(f, "", "  ")
	return append(data, '\n'), err
}

// Waivers are the decisions that hold for the current texts.
type Waivers []Waiver

func (f WaiverFile) For(source, target string) Waivers {
	var out Waivers
	for _, w := range f.Items {
		if w.SourceSHA256 == source && w.TargetSHA256 == target {
			out = append(out, w)
		}
	}
	return out
}

func (w Waivers) branch(id string) string {
	for _, v := range w {
		if v.Kind == WaiveBranch && v.Branch == id && v.BranchIDVersion == branchVersion {
			return v.Reason
		}
	}
	return ""
}

func (w Waivers) nondeterministic(k Case) bool {
	return slices.ContainsFunc(w, func(v Waiver) bool {
		return v.Kind == WaiveNondeterministic && v.Case == k.Name && v.CaseSHA256 == k.Hash
	})
}
