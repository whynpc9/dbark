package profile

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
)

// ProgramsVersion covers the item names, the restriction rule and the
// function list. Profiles without this section keep their identity and
// remain valid for table migration, but never admit program compilation.
const ProgramsVersion = 1

// ProgramItems is the complete set recorded by each target adapter.
var ProgramItems = []string{
	"prog_autonomous_transaction", "prog_commit_in_procedure", "prog_default_parameters", "prog_dynamic_sql",
	"prog_exception_model", "prog_function_list", "prog_function_out_parameters", "prog_instance_mode",
	"prog_instead_of_triggers", "prog_language", "prog_multiple_result_sets", "prog_object_recheck",
	"prog_object_status", "prog_overloading", "prog_procedure_inout_parameters", "prog_procedure_out_parameters",
	"prog_refcursor", "prog_routine_recursion", "prog_sandbox_isolation", "prog_sandbox_workspace",
	"prog_statement_triggers", "prog_transition_tables", "prog_trigger_nesting", "prog_trigger_recursion",
}

// A missing item here leaves the whole combination restricted. Validity
// readback may be known to be unsupported, but must never be unknown.
var (
	programGates    = []string{"prog_instance_mode", "prog_sandbox_workspace", "prog_sandbox_isolation", "prog_function_list"}
	programReadback = []string{"prog_object_status", "prog_object_recheck"}
)

type Programs struct {
	Version         int      `json:"version"`
	Restricted      bool     `json:"restricted"`
	Restrictions    []string `json:"restrictions"`
	FunctionsSHA256 string   `json:"functions_sha256,omitempty"`
	FunctionCount   int      `json:"function_count,omitempty"`
}

// Functions lists lower-case built-in names exported from the live server.
// It says that a name resolves, not that a call is safe or equivalent.
type Functions struct {
	FormatVersion          int      `json:"format_version"`
	EnvironmentFingerprint string   `json:"environment_fingerprint"`
	Names                  []string `json:"names"`    // from the catalog, or resolved one by one
	Forms                  []string `json:"forms"`    // calls with their own grammar, each executed
	Packages               []string `json:"packages"` // package.routine, where the server has packages
}

const functionsFile = "functions.json"

// SetFunctions normalizes and attaches the exported list. Unquoted names
// fold on every supported target, so the list is case insensitive.
func (r *Report) SetFunctions(names, forms, packages []string) {
	fold := func(in []string) []string {
		out := make([]string, 0, len(in))
		for _, s := range in {
			out = append(out, strings.ToLower(s))
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	r.Functions = &Functions{FormatVersion: FormatVersion, Names: fold(names), Forms: fold(forms), Packages: fold(packages)}
}

// Has reports whether the live server resolved an unquoted built-in name.
func (f *Functions) Has(name string) bool {
	if f == nil {
		return false
	}
	name = strings.ToLower(name)
	for _, list := range [][]string{f.Names, f.Forms, f.Packages} {
		if _, ok := slices.BinarySearch(list, name); ok {
			return true
		}
	}
	return false
}

func (f *Functions) count() int { return len(f.Names) + len(f.Forms) + len(f.Packages) }

func (f *Functions) valid(fingerprint string) bool {
	if f.FormatVersion != FormatVersion || f.EnvironmentFingerprint != fingerprint || len(f.Names) == 0 {
		return false
	}
	for _, list := range [][]string{f.Names, f.Forms, f.Packages} {
		for i, s := range list {
			if s == "" || s != strings.ToLower(s) || i > 0 && list[i-1] >= s {
				return false
			}
		}
	}
	return true
}

// restrictions derives the verdict. Nothing in a profile can assert it.
func (r Report) restrictions(functions bool) []string {
	out := []string{}
	for _, k := range programGates {
		if !r.Tested(k) || k == "prog_function_list" && !functions {
			out = append(out, k)
		}
	}
	for _, k := range programReadback {
		c := r.Profile.Capabilities[k]
		if c.Provenance != "tested" || c.State == Unverified {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// ProgramRestrictions explains why this report cannot admit `prog compile`
// or `prog test`. Only an empty result permits them. A profile that predates
// the program section, or lost its evidence or function list, is restricted.
func (r Report) ProgramRestrictions() []string {
	p := r.Profile.Programs
	if p == nil {
		return []string{"programs_not_probed"}
	}
	return r.restrictions(r.Functions != nil)
}

func (r Report) validPrograms() bool {
	p := r.Profile.Programs
	if p == nil {
		// Old profiles have no items. Do not accept items without a verdict.
		for _, k := range ProgramItems {
			if _, ok := r.Profile.Capabilities[k]; ok {
				return false
			}
		}
		return true
	}
	if p.Version != ProgramsVersion || p.Restricted != (len(p.Restrictions) > 0) ||
		(p.FunctionsSHA256 == "") != (p.FunctionCount == 0) {
		return false
	}
	for _, k := range ProgramItems {
		if _, ok := r.Profile.Capabilities[k]; !ok {
			return false
		}
	}
	return slices.Equal(p.Restrictions, r.restrictions(p.FunctionsSHA256 != ""))
}

func (r *Report) readFunctions(dir string, limit int64) error {
	p := r.Profile.Programs
	if p == nil || p.FunctionsSHA256 == "" {
		return nil
	}
	data, err := artifact.ReadFile(filepath.Join(dir, functionsFile), limit)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var f Functions
	if err != nil || artifact.SHA256(data) != p.FunctionsSHA256 || artifact.Decode(data, &f) != nil ||
		!f.valid(r.Profile.EnvironmentFingerprint) || f.count() != p.FunctionCount {
		return artifact.ErrInvalid
	}
	r.Functions = &f
	return nil
}
