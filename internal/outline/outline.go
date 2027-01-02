// Package outline lists the statements, branches, table accesses and calls of
// a T-SQL or PL/pgSQL definition. It supports test design and triage. It does
// not bind names, check types or prove that a definition compiles.
package outline

import (
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

const (
	// FormatVersion covers the JSON shape and the meaning of its codes.
	FormatVersion = 1
	// BranchIDVersion changes whenever the same source could get other ids.
	BranchIDVersion = 1

	Complete = "complete"
	// Partial means that some source text was not understood. Branch coverage
	// of such an object is unknown, whatever the listed branches say.
	Partial = "outline_partial"
)

// Source is the full CREATE or ALTER text from sys.sql_modules or
// pg_get_functiondef, with the session option stored next to it.
type Source struct {
	Dialect             sqlsyntax.Dialect
	SQL                 string
	QuotedIdentifierOff bool
}

// Outline is a flat document. Every list is in source order. Names appear in
// it, but literals and predicates do not. Handle it like the definition.
type Outline struct {
	FormatVersion   int         `json:"format_version"`
	BranchIDVersion int         `json:"branch_id_version"`
	Dialect         string      `json:"dialect"`
	SourceSHA256    string      `json:"source_sha256"`
	Status          string      `json:"status"`
	Object          Object      `json:"object"`
	Statements      []Statement `json:"statements"`
	Branches        []Branch    `json:"branches"`
	Accesses        []Access    `json:"accesses"`
	Calls           []Call      `json:"calls"`
	Dynamic         []Dynamic   `json:"dynamic"`
	Problems        []Problem   `json:"problems"`
}

// At is a half-open byte range in the source. Line and Column locate Start,
// from one, in Unicode code points.
type At struct {
	Start  int `json:"start"`
	End    int `json:"end"`
	Line   int `json:"line"`
	Column int `json:"column"`
}

// Object describes the header as written. The catalog stays authoritative,
// for example after sp_rename. Kind is procedure, scalar_function,
// table_function, inline_table_function, trigger, trigger_function or unknown.
type Object struct {
	Kind     string   `json:"kind"`
	Name     []string `json:"name"`
	Language string   `json:"language"`
	// The rest describes T-SQL triggers only.
	On     []string `json:"on,omitempty"`
	Timing string   `json:"timing,omitempty"`
	Events []string `json:"events,omitempty"`
}

// Statement is one source statement. Parent is an index into Statements, or -1
// at the top level. Branch is the innermost branch that leads to it.
type Statement struct {
	Kind   string `json:"kind"`
	Label  string `json:"label,omitempty"`
	Parent int    `json:"parent"`
	Branch string `json:"branch"`
	At     At     `json:"at"`
	arm    *arm
}

// Branch is one alternative of a decision. Implicit ones have no source text
// of their own: a missing ELSE, a loop that never runs, an error that no
// handler catches. They still need a test or an explicit approval.
type Branch struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Role     string `json:"role"`
	Implicit bool   `json:"implicit"`
	// Parent is the enclosing branch, or empty at the top level.
	Parent string `json:"parent"`
	// Conditions holds the condition names of a PL/pgSQL exception handler.
	Conditions []string `json:"conditions,omitempty"`
	// At covers the alternative, or the whole decision if Implicit.
	At At `json:"at"`
}

// Access names a table-like object. Mode is read, write, ddl, sequence or type.
// Kind is relation, temp_table, table_variable, transition_table, cte or
// unresolved, which means that no static name identifies the object. A write to
// a cte changes the tables that the CTE reads, which are listed next to it.
type Access struct {
	Mode   string   `json:"mode"`
	Op     string   `json:"op"`
	Kind   string   `json:"kind"`
	Name   []string `json:"name"`
	Reason string   `json:"reason,omitempty"`
	Branch string   `json:"branch"`
	At     At       `json:"at"`
	arm    *arm
}

// Call resolutions. None of them claims that the callee exists.
const (
	// Builtin follows from syntax alone: a keyword function, or a one-part
	// scalar call in T-SQL, where user-defined ones need a schema.
	Builtin = "builtin"
	// Qualified has a schema.
	Qualified = "qualified"
	// Unqualified depends on search_path or the caller's default schema.
	Unqualified = "unqualified"
	// Unresolved cannot be identified from the text. Reason says why.
	Unresolved = "unresolved"
)

// Call is a static call site. Kind is procedure, function, table_function or
// method. Overloads, operators and triggers fired by DML are not resolved.
type Call struct {
	Kind       string   `json:"kind"`
	Name       []string `json:"name"`
	Resolution string   `json:"resolution"`
	Reason     string   `json:"reason,omitempty"`
	Branch     string   `json:"branch"`
	At         At       `json:"at"`
	arm        *arm
}

// Dynamic is a point where text becomes SQL at run time. What it reads, writes
// or calls is absent from the outline. Constant reports that the text is made
// of literals only. It is still not analyzed.
type Dynamic struct {
	Kind     string   `json:"kind"`
	Name     []string `json:"name,omitempty"`
	Constant bool     `json:"constant"`
	Branch   string   `json:"branch"`
	At       At       `json:"at"`
	arm      *arm
}

// Problem locates source text that the outline does not cover.
type Problem struct {
	Reason string `json:"reason"`
	At     At     `json:"at"`
}

// Branch finds a branch by id. Ids are only meaningful within one object.
func (o *Outline) Branch(id string) (Branch, bool) {
	i := slices.IndexFunc(o.Branches, func(b Branch) bool { return b.ID == id })
	if i < 0 {
		return Branch{}, false
	}
	return o.Branches[i], true
}

var errInvalid = errors.New("invalid outline")

// Decode reads an outline and checks its internal references. It cannot tell
// whether the outline belongs to a source. Compare SourceSHA256 or rebuild it.
func Decode(data []byte) (*Outline, error) {
	o := &Outline{}
	if err := artifact.Decode(data, o); err != nil {
		return nil, err
	}
	if o.FormatVersion != FormatVersion || o.BranchIDVersion != BranchIDVersion ||
		o.Status != Complete && o.Status != Partial || (o.Status == Partial) != (len(o.Problems) > 0) {
		return nil, errInvalid
	}
	ids := map[string]bool{"": true}
	for _, b := range o.Branches {
		if b.ID == "" || ids[b.ID] {
			return nil, errInvalid
		}
		ids[b.ID] = true
	}
	ok := true
	for _, b := range o.Branches {
		ok = ok && ids[b.Parent] && b.Parent != b.ID
	}
	for i, s := range o.Statements {
		ok = ok && ids[s.Branch] && s.Parent >= -1 && s.Parent < i
	}
	for _, a := range o.Accesses {
		ok = ok && ids[a.Branch]
	}
	for _, c := range o.Calls {
		ok = ok && ids[c.Branch]
	}
	for _, d := range o.Dynamic {
		ok = ok && ids[d.Branch]
	}
	if !ok {
		return nil, errInvalid
	}
	return o, nil
}
