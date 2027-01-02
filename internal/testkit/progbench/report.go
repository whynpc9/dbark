package progbench

import (
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
)

// Reference runs never supply an observer, agent submissions or a score.
type Control struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Difficulty string          `json:"difficulty"`
	Binding    Binding         `json:"catalog"`
	Status     string          `json:"status"`
	Reason     string          `json:"reason,omitempty"`
	Gate       *Gate           `json:"reference_gate,omitempty"`
	Mutations  map[string]Gate `json:"mutations,omitempty"`
	Negative   map[string]Gate `json:"negative_tests,omitempty"`
}

type Controls struct {
	Session
	Mode     string    `json:"mode"`
	Observed time.Time `json:"observed_at"`
	Verified int       `json:"verified_tasks"`
	Cases    int       `json:"verified_cases"`
	Rejected int       `json:"rejected_mutations"`
	Tasks    []Control `json:"tasks"`
}

type Score struct {
	Session
	Mode     string      `json:"mode"`
	Observed time.Time   `json:"observed_at"`
	Observer Observer    `json:"observer"`
	Summary  Summary     `json:"summary"`
	Tasks    []TaskScore `json:"tasks"`
}

// Intake freezes the handoff before any external program sees a draft. The
// operator, not the participant, maintains the separate observer record.
func (c Corpus) Intake(dir string, s Session, final bool) (Submissions, Observer, error) {
	var obs Observer
	if s.Check(dir) != nil || s.Route != c.Route || s.CorpusHash != c.Files.Hash() || s.CorpusVersion != c.Version {
		return nil, obs, artifact.ErrInvalid
	}
	if final {
		b, err := artifact.ReadPrivate(dir, "observer.json", maxFile)
		if err != nil {
			return nil, obs, artifact.ErrInvalid
		}
		obs, err = c.Observer(b, s.InputHash)
		if err != nil {
			return nil, obs, err
		}
	} else if _, err := os.Lstat(filepath.Join(dir, "observer.json")); !os.IsNotExist(err) {
		// The independent observer seals the session before private replay.
		// No feedback (or extension of the ledger) may follow that boundary.
		return nil, obs, artifact.ErrInvalid
	}
	raw, err := ReadDrop(filepath.Join(dir, "submissions"))
	if err != nil {
		return nil, obs, err
	}
	drafts, err := c.Split(raw)
	if err != nil || len(drafts) == 0 || drafts.Freeze(dir) != nil {
		return nil, obs, artifact.ErrInvalid
	}
	return drafts, obs, nil
}

// Finish publishes no hidden signal in feedback mode. Any measured false
// equivalence must remain in the immutable record, even when a later
// iteration corrected it.
func (s Session) Finish(dir string, rows []TaskScore, obs Observer) (Summary, error) {
	if obs.InputHash == "" {
		// Even a caller that supplied private judgments by accident
		// must not receive them in an artifact marked as feedback.
		var public []TaskScore
		for _, row := range rows {
			if len(row.Attempts) == 0 {
				continue
			}
			if !slices.Contains([]string{"tested", "failed"}, row.Status) || row.Reason != "" {
				return Summary{}, artifact.ErrInvalid
			}
			for _, a := range row.Attempts {
				if a.Hidden != nil || a.Verdict != "" || a.Gate != nil && a.Gate.Tested() && !a.Gate.Bound(row.Kind) {
					return Summary{}, artifact.ErrInvalid
				}
			}
			public = append(public, row)
		}
		if len(public) == 0 {
			return Summary{}, artifact.ErrInvalid
		}
		hash, err := artifact.Hash(public)
		if err != nil {
			return Summary{}, err
		}
		name := "feedback-" + hash + ".json"
		return Summary{}, Save(filepath.Join(dir, name), struct {
			FormatVersion int         `json:"format_version"`
			Mode          string      `json:"mode"`
			Tasks         []TaskScore `json:"tasks"`
		}{FormatVersion, "feedback", public})
	}
	if obs.InputHash != s.InputHash || !obs.Isolated || !obs.SkillsLoaded {
		return Summary{}, artifact.ErrInvalid
	}
	sum := Summarize(rows, obs)
	result := Score{s, "agent", time.Now().UTC(), obs, sum, rows}
	return sum, Save(filepath.Join(dir, "score.json"), result)
}
