package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
)

// RoutineType is the target type of a parameter, return value or result
// column. It follows the column rules with two exceptions. A type cannot carry
// the CHECK constraint that keeps the range of a tinyint column. And DM8 counts
// the length of CHAR and VARCHAR in bytes inside programs, even if it is
// declared in characters, so a program needs room for the UTF-8 form.
type RoutineType struct {
	Target   string   `json:"target_type"`
	Behavior []string `json:"behavior_changes,omitempty"`
}

// RoutineType reports false for a type without an exact mapping.
func (c Contract) RoutineType(col catalog.Column) (RoutineType, bool) {
	if c.Source.Kind != "sqlserver" || c.Target.Kind != "dm8" {
		return RoutineType{}, false // other routes have their own rules
	}
	m := mapping(col)
	if m.Decision == Blocked || m.Target == "" {
		return RoutineType{}, false
	}
	target, _, checked := strings.Cut(m.Target, " CHECK ")
	out := RoutineType{Target: target, Behavior: slices.Clone(m.Behavior)}
	if checked {
		out.Behavior = append(out.Behavior, "range_not_enforced")
	}
	switch col.Type {
	case "char", "varchar", "nchar", "nvarchar":
		// At most three bytes per source unit: a UTF-16 unit, or one byte of a
		// code page. CHAR would pad to a number of bytes, which depends on the
		// text, so VARCHAR takes its place.
		units := col.MaxBytes
		if strings.HasPrefix(col.Type, "n") {
			units /= 2
		}
		out.Target = fmt.Sprintf("VARCHAR(%d)", 3*units)
		out.Behavior = []string{"program_length_in_bytes", "length_limit_not_enforced"}
		if strings.HasSuffix(col.Type, "nchar") || col.Type == "char" {
			out.Behavior = append(out.Behavior, "fixed_length_not_padded")
		}
	}
	return out, true
}

// ColumnTypes are the declared types of the planned target table.
func (o Entry) ColumnTypes() ([]string, bool) {
	if o.Kind != "table" || len(o.Mappings) != len(o.Columns) {
		return nil, false
	}
	out := make([]string, len(o.Mappings))
	for i, m := range o.Mappings {
		out[i], _, _ = strings.Cut(m.Target, " CHECK ")
	}
	return out, true
}

// SandboxTable renders the planned CREATE TABLE for a sandbox namespace.
// Nothing but the namespace and an identity seed differs from the migration.
func (c Contract) SandboxTable(o Entry, namespace string) (string, error) {
	if namespace == "" || namespace == c.Target.Namespace || o.Kind != "table" {
		return "", artifact.ErrInvalid
	}
	// A table's approved function calls are qualified to the migration
	// namespace. Sandbox jobs have no grant to reproduce that dependency.
	if o.Layout.HasCalls() {
		return "", artifact.ErrInvalid
	}
	c.Target.Namespace = namespace
	o.TargetName = quote(namespace) + "." + quote(o.PhysicalName())
	if o.Counter != nil {
		// The migration computes the seed from captured rows. Fixtures state
		// every identity value, so any valid seed will do.
		return c.CreateSeededTable(o, min(max(o.Counter.Start, o.Counter.Minimum), o.Counter.Maximum))
	}
	return c.CreateTable(o)
}

// DM8ProgramKey applies the name rules again to programs. An approved
// exclusion in the table plan suppresses its collision and spelling errors,
// so the reserved mapping alone is not permission to create that name.
func DM8ProgramKey(name string) (string, error) {
	if !identifier(name) || !validSpelling(name) || forbiddenObject(name) {
		return "", artifact.ErrInvalid
	}
	return fold(name), nil
}
