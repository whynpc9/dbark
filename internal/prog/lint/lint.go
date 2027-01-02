// Package lint checks the SQL that an agent wrote before it reaches any
// database. It accepts a closed subset: what it does not recognize is an
// error. It is a filter in front of the sandbox, not the security boundary.
package lint

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
)

// Finding locates one error. Line and Column count from one, in code points.
// Name is an identifier from the file. Literals never appear here.
type Finding struct {
	Code   string `json:"code"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Name   string `json:"name,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

// ReportVersion covers results/lint.json.
const ReportVersion = 1

// Report is the content of results/lint.json.
type Report struct {
	FormatVersion int               `json:"format_version"`
	Status        string            `json:"status"` // lint_ok or lint_failed
	StableID      string            `json:"stable_id"`
	Rules         string            `json:"rules"`
	Findings      []Finding         `json:"findings"`
	Inputs        map[string]string `json:"inputs"`
}

// Functions is the list of built-in names exported from the live target.
type Functions interface{ Has(name string) bool }

type Input struct {
	File      string
	SQL       []byte
	Context   progctx.Context
	Functions Functions
}

// Dialect is the target seam.
type Dialect struct {
	// Rules identifies the grammar, the allowed functions and their checks.
	Rules string
	// Kinds are the object kinds that this grammar covers.
	Kinds []string
	// Allowed lists the built-in functions that are both safe and exported.
	Allowed func(Functions) []string
	// Header renders a correct first line for the planned object.
	Header func(progctx.Target) string
	// ReadsClock reports whether accepted SQL calls a function whose value
	// changes between two calls.
	ReadsClock func(sql []byte) bool
	// ClockFor refines ReadsClock for a call to a checked routine. Without
	// a refinement every clock in that routine counts for every case.
	ClockFor func(Input) func(args []any, omitted []bool) bool
	run      func(Input) []Finding
}

var dialects = map[string]Dialect{
	"dm8": {Rules: DM8Rules, Kinds: []string{inventory.ScalarFunction, inventory.Procedure, inventory.Trigger}, Allowed: dm8Allowed, Header: dm8Header, ReadsClock: dm8ReadsClock, ClockFor: dm8ClockFor, run: dm8Lint},
}

func For(target string) (Dialect, bool) { d, ok := dialects[target]; return d, ok }

const maxFindings = 100

// Run returns every finding in source order. An empty result is the only
// success.
func (d Dialect) Run(in Input) []Finding {
	if !slices.Contains(d.Kinds, in.Context.Target.Kind) || in.Functions == nil || len(in.Context.Blockers) > 0 {
		return []Finding{{Code: "unsupported_object", File: in.File, Line: 1, Column: 1}}
	}
	out := d.run(in)
	slices.SortStableFunc(out, func(a, b Finding) int {
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return a.Column - b.Column
	})
	out = slices.Compact(out)
	if len(out) > maxFindings {
		out = out[:maxFindings]
	}
	for i := range out {
		out[i].File = in.File
	}
	return out
}

func set(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(words) {
		out[w] = true
	}
	return out
}
