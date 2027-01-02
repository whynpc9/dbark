package disposition

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/artifact"
)

const (
	FormatVersion      = 2
	Translate          = "translate"
	Reimplement        = "reimplement"
	ReplaceWithBuiltin = "replace_with_builtin"
	MoveToApp          = "move_to_app"
	Exclude            = "exclude"
)

var ErrPlan = errors.New("invalid disposition proposal")

// Plan is agent-authored. Nothing in it, including an exact observation
// hash, grants permission to skip a check.
type Plan struct {
	FormatVersion int          `json:"format_version"`
	Strategy      string       `json:"strategy"`
	Reason        string       `json:"reason"`
	Destination   string       `json:"destination,omitempty"`
	Differences   []Difference `json:"differences"`
	Testing       []TestPlan   `json:"testing_strategy,omitempty"`
}

type Difference struct {
	ID          string `json:"id"`
	Description string `json:"description,omitempty"`
	Reason      string `json:"reason"`
	Impact      string `json:"impact"`
	Case        string `json:"case"`
	Observation string `json:"observation"`
	Hash        string `json:"difference_hash"`
}

type TestPlan struct {
	Risk  string   `json:"risk"`
	Plan  string   `json:"plan"`
	Cases []string `json:"cases"`
}

var (
	caseName    = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,63}$")
	observation = regexp.MustCompile("^(return|out_params[.][1-9][0-9]{0,3}|result_sets[.]([1-9]|[12][0-9]|3[0-2]))$")
	digest      = regexp.MustCompile("^[0-9a-f]{64}$")
)

func text(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && len(s) <= 2000 && !strings.ContainsFunc(s, unicode.IsControl)
}

func (p Plan) SQL() bool {
	return p.Strategy == Translate || p.Strategy == Reimplement || p.Strategy == ReplaceWithBuiltin
}

// Parse supports the original absence of a disposition as plain translation.
// A supplied document must be complete. Never default missing decisions.
func Parse(data []byte, risks []string) (Plan, error) {
	p := Plan{}
	if data == nil {
		return Plan{FormatVersion: FormatVersion, Strategy: Translate, Differences: []Difference{}}, nil
	}
	// V1 admitted only the two scalar strategies with no exceptions.
	// Preserve exactly that input shape, never interpret it as a waiver.
	var legacy struct {
		FormatVersion int      `json:"format_version"`
		Strategy      string   `json:"strategy"`
		Differences   []string `json:"differences"`
	}
	if artifact.Decode(data, &legacy) == nil && legacy.FormatVersion == 1 && legacy.Differences != nil &&
		len(legacy.Differences) == 0 && (legacy.Strategy == Translate || legacy.Strategy == Reimplement) {
		return Plan{FormatVersion: FormatVersion, Strategy: legacy.Strategy, Differences: []Difference{}}, nil
	}
	if artifact.Decode(data, &p) != nil || p.FormatVersion != FormatVersion || !text(p.Reason) || p.Differences == nil ||
		!p.SQL() && p.Strategy != MoveToApp && p.Strategy != Exclude ||
		p.Strategy == MoveToApp && !text(p.Destination) || p.Strategy != MoveToApp && p.Destination != "" ||
		!p.SQL() && (len(p.Differences) != 0 || len(p.Testing) != 0) {
		return Plan{}, ErrPlan
	}
	seen := map[string]bool{}
	for _, d := range p.Differences {
		if !Known(d.ID) && d.ID != Novel || d.ID == Novel && !text(d.Description) || d.ID != Novel && d.Description != "" ||
			!text(d.Reason) || !text(d.Impact) || !caseName.MatchString(d.Case) || seen[d.Case] ||
			!observation.MatchString(d.Observation) || !digest.MatchString(d.Hash) {
			return Plan{}, ErrPlan
		}
		seen[d.Case] = true
	}
	seen = map[string]bool{}
	for _, item := range p.Testing {
		if !slices.Contains(risks, item.Risk) || seen[item.Risk] || !text(item.Plan) || len(item.Cases) == 0 {
			return Plan{}, ErrPlan
		}
		seen[item.Risk] = true
		names := map[string]bool{}
		for _, name := range item.Cases {
			if !caseName.MatchString(name) || names[name] {
				return Plan{}, ErrPlan
			}
			names[name] = true
		}
	}
	return p, nil
}

// Cases checks all references against the currently parsed suite. Stale
// proposals cannot silently turn into a waiver of a different case.
func (p Plan) Cases(names []string) bool {
	for _, item := range p.Testing {
		for _, name := range item.Cases {
			if !slices.Contains(names, name) {
				return false
			}
		}
	}
	for _, d := range p.Differences {
		if !slices.Contains(names, d.Case) {
			return false
		}
	}
	return true
}

func (p Plan) Difference(name string) (Difference, bool) {
	for _, v := range p.Differences {
		if v.Case == name {
			return v, true
		}
	}
	return Difference{}, false
}

func (p Plan) ForRisk(risk string) (TestPlan, bool) {
	for _, v := range p.Testing {
		if v.Risk == risk {
			return v, true
		}
	}
	return TestPlan{}, false
}
