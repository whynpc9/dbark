// Package difftest runs the same declared cases against the selected source and
// the target sandbox, compares what both sides did and reports which branches
// the cases claim to cover. It opens no connection itself.
package difftest

import (
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/value"
)

const (
	// Scalar cases retain their original, smaller observation contract.
	ScalarCaseVersion    = 1
	ProcedureCaseVersion = 2
	CaseVersion          = TriggerCaseVersion
	// ReportVersion covers results/test.json and the meaning of its hashes.
	ReportVersion = 4
	// Rules changes whenever the same observations could get another verdict:
	// comparison, error categories, nondeterminism and coverage.
	RulesVersion = 5
	Rules        = "prog_difftest_v5"
	// SourceTwin remains the default. The production runner supplies its
	// own approval hash and protects observations on both sides.
	SourceTwin         = "source_twin"
	ProductionReadonly = "production_readonly"
)

// Field is a parameter, a return value or a table column on both sides.
type Field struct {
	Source string         // as the source wrote it, without the @ of T-SQL
	Target string         // exact target name
	Type   string         // planned target type
	Column catalog.Column // source declaration, which fixes the comparison type
	// HasDefault applies to parameters, the rest to columns.
	HasDefault bool
	Output     bool // T-SQL OUTPUT parameters are also inputs
	Identity   bool
	Computed   bool // both servers derive it, so a fixture cannot set it
	RowVersion bool // the source server always assigns its own value
}

func (f Field) domain() (value.Type, error) {
	t, err := value.Describe(f.Column)
	t.Nullable = true // a parameter or a result may always be NULL
	return t, err
}

type Table struct {
	StableID     string
	Schema, Name string // source
	Target       string
	Columns      []Field
}

// Contract is what the plan and the inventory say about one routine. Every
// case is checked against it before any server sees a value.
type Contract struct {
	StableID   string
	Schema     string
	Name       string
	Target     string
	Parameters []Field
	Procedure  *Procedure
	Trigger    *Trigger
	Review     Review
	Returns    Field
	Tables     []Table
	Outline    *outline.Outline
	// SourceClocks tells for each called routine, as schema.name in lower
	// case, whether it reads a clock. TargetClock counts reads that could
	// affect any case, including calls whose arguments we cannot trace.
	SourceClocks map[string]bool
	TargetClock  bool
	// ClockFor can rule out target reads guarded by known input values.
	ClockFor func(args []any, omitted []bool) bool
	// Private keeps values and server messages out of every report, because
	// the workspace may hold real rows.
	Private bool
	// The report binds to the exact target text and to both registrations.
	TargetSHA256, Twin, Sandbox string
}
