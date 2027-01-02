package sandbox

import (
	"context"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
)

// ViewSpec is a closed, planner-generated view over local fixture tables.
// The DDL must contain the complete quoted output column list. Columns
// carries physical declarations, not source names or agent-provided SQL.
type ViewSpec struct {
	TableSpec
	Columns []catalog.Column
	Tables  []string
}

// ViewInspector verifies identity, projection and the exact underlying
// tables. Pin the returned fingerprint immediately after executing the
// planned DDL and recheck it before every use. DM8 rewrites view text.
type ViewInspector interface {
	ViewFingerprint(context.Context, Physical, ViewSpec) (string, error)
}

func TriggerView(c plan.Contract, o plan.Entry, namespace string) (ViewSpec, error) {
	ddl, err := c.SandboxTriggerView(o, namespace)
	if err != nil {
		return ViewSpec{}, err
	}
	spec := ViewSpec{TableSpec: TableSpec{StableID: o.StableID, Name: o.PhysicalName(), DDL: ddl}, Columns: o.Physical().Columns}
	tables, err := c.TriggerViewTables(o)
	if err != nil {
		return ViewSpec{}, err
	}
	for _, table := range tables {
		spec.Tables = append(spec.Tables, table.PhysicalName())
	}
	return spec, nil
}
