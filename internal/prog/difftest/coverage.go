package difftest

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/outline"
)

// Declared is the only coverage basis of this version: the cases say which
// branches they take, and nothing measures it.
const Declared = "declared"

// clocks are the T-SQL functions whose value changes between two calls, or
// depends on a counter that no fixture describes.
var clocks = map[string]bool{"getdate": true, "getutcdate": true, "sysdatetime": true, "sysutcdatetime": true, "sysdatetimeoffset": true,
	"current_timestamp": true, "current_date": true, "newid": true, "newsequentialid": true, "rand": true, "crypt_gen_random": true,
	"ident_current": true}

// ReadsClock reports whether a call can change its value by itself. known
// answers for the routines that the object calls. An unknown one counts.
func ReadsClock(call outline.Call, known map[string]bool) bool {
	parts := call.Name
	if len(parts) == 3 {
		parts = parts[1:] // triage admits no other database
	}
	name := strings.ToLower(strings.Join(parts, "."))
	if call.Resolution == outline.Builtin {
		return clocks[name]
	}
	clock, ok := known[name]
	return !ok || clock
}

func (c *Contract) sourceReadsClock() bool {
	return slices.ContainsFunc(c.Outline.Calls, func(call outline.Call) bool { return ReadsClock(call, c.SourceClocks) })
}

// clock reports whether the case claims to pass a clock call: one outside of
// all branches, or one in a covered branch or around it. A value such as the
// current date repeats within a run, so two executions alone cannot tell.
func (c *Contract) clock(k Case) bool {
	taken := map[string]bool{"": true}
	for _, id := range k.Covers {
		for id != "" && !taken[id] {
			taken[id] = true
			b, _ := c.Outline.Branch(id)
			id = b.Parent
		}
	}
	return slices.ContainsFunc(c.Outline.Calls, func(call outline.Call) bool {
		return taken[call.Branch] && ReadsClock(call, c.SourceClocks)
	})
}

type BranchCoverage struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Role     string `json:"role"`
	Implicit bool   `json:"implicit"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	// Cases declare that they take this branch.
	Cases []string `json:"cases"`
	// Waived is the reason of a person who accepted it without a case.
	Waived string `json:"waived,omitempty"`
}

// DefaultCoverage lists the cases that leave a parameter to its default. The
// catalogs show that a default exists, but only a call shows its value.
type DefaultCoverage struct {
	Parameter string   `json:"parameter"`
	Cases     []string `json:"cases"`
}

type Coverage struct {
	Basis string `json:"basis"`
	// Status is complete, incomplete, or unknown for a partial outline,
	// whose list of branches proves nothing. It is waived when a person
	// accepted each branch that has no case.
	Status          string            `json:"status"`
	SourceSHA256    string            `json:"source_sha256"`
	BranchIDVersion int               `json:"branch_id_version"`
	Branches        []BranchCoverage  `json:"branches"`
	Uncovered       []string          `json:"uncovered"`
	Defaults        []DefaultCoverage `json:"defaults"`
}

func (c *Contract) coverage(cases []Case, w Waivers) Coverage {
	o := c.Outline
	r := Coverage{Basis: Declared, Status: "complete", SourceSHA256: o.SourceSHA256, BranchIDVersion: o.BranchIDVersion,
		Branches: []BranchCoverage{}, Uncovered: []string{}, Defaults: []DefaultCoverage{}}
	for _, b := range o.Branches {
		v := BranchCoverage{ID: b.ID, Kind: b.Kind, Role: b.Role, Implicit: b.Implicit, Line: b.At.Line, Column: b.At.Column, Cases: []string{}}
		for _, k := range cases {
			if slices.Contains(k.Covers, b.ID) {
				v.Cases = append(v.Cases, k.Name)
			}
		}
		if len(v.Cases) == 0 {
			if v.Waived = w.branch(b.ID); v.Waived == "" {
				r.Uncovered, r.Status = append(r.Uncovered, b.ID), "incomplete"
			} else if r.Status == "complete" {
				r.Status = "waived"
			}
		}
		r.Branches = append(r.Branches, v)
	}
	for i, f := range c.Parameters {
		if !f.HasDefault {
			continue
		}
		d := DefaultCoverage{Parameter: f.Source, Cases: []string{}}
		for _, k := range cases {
			if k.Omitted[i] {
				d.Cases = append(d.Cases, k.Name)
			}
		}
		if len(d.Cases) == 0 {
			r.Status = "incomplete"
		}
		r.Defaults = append(r.Defaults, d)
	}
	if o.Status != outline.Complete {
		r.Status = "unknown"
	}
	return r
}
