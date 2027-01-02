package difftest

import (
	"slices"
	"strconv"

	"go.yaml.in/yaml/v3"
)

const (
	TriggerCaseVersion = 3
	maxStatements      = 32
	// Keep room for driver parameters under SQL Server's 2100 limit.
	maxDMLValues = 2000
)

// Trigger is the only DML entry point. The parent may be a view. Tables
// holds physical fixtures only, including all tables behind such a view.
// A separate trigger function, if any, is identified independently.
type Trigger struct {
	QualifiedName string
	FunctionID    string
	Parent        Table
	Timing, Level string
	Events        []string
}

// DML holds typed values and column positions. Neither the table nor any
// column name is copied from a test file into a statement.
type DML struct {
	Op         string
	Rows       [][]any
	Set, Where []Assignment
	All        bool
	Affected   int64
}

type Assignment struct {
	Column int
	Value  any
}

func (p *parser) dml(t *Trigger, call *yaml.Node) []DML {
	v := p.fields(call, "dml")["dml"]
	if v == nil {
		p.fail(call, "missing_dml", "", "write one DML mapping or a list of them")
	}
	list := []*yaml.Node{v}
	if v.Kind == yaml.SequenceNode {
		list = v.Content
	}
	if len(list) == 0 || len(list) > maxStatements {
		p.fail(v, "dml_count", "", "write 1 to 32 statements")
	}
	var out []DML
	total := 0
	for _, node := range list {
		f := p.fields(node, "op", "table", "rows", "set", "all", "where", "affected")
		name := f["table"]
		if name == nil || name.ShortTag() != "!!str" || !named(name.Value, t.Parent.Schema, t.Parent.Name) {
			p.fail(orNode(name, node), "wrong_trigger_table", "", "use the source relation on which this trigger fires")
		}
		op := f["op"]
		if op == nil || op.ShortTag() != "!!str" || !slices.Contains(t.Events, op.Value) {
			p.fail(orNode(op, node), "wrong_trigger_event", "", "choose an event of this trigger")
		}
		d := DML{Op: op.Value}
		n := f["affected"]
		if n == nil || n.ShortTag() != "!!int" || !integerText.MatchString(n.Value) || n.Value[0] == '-' {
			p.fail(orNode(n, node), "expected_affected_rows", "", "declare the exact affected row count")
		}
		count, err := strconv.ParseInt(n.Value, 10, 64)
		if err != nil || count > 100_000 {
			p.fail(n, "expected_affected_rows", "", "the count must fit the table observation limit")
		}
		d.Affected = count
		if d.Op == "insert" {
			rows := f["rows"]
			if rows == nil || rows.Kind != yaml.SequenceNode || len(rows.Content) == 0 || len(f) != 4 {
				p.fail(node, "invalid_insert", "", "give rows as a nonempty list of mappings")
			}
			if int64(len(rows.Content)) != d.Affected {
				p.fail(n, "insert_count_mismatch", "", "one inserted row per mapping")
			}
			total += len(rows.Content)
			if total > maxRows || len(t.Parent.Columns) == 0 || len(rows.Content)*len(t.Parent.Columns) > maxDMLValues {
				p.fail(rows, "too_many_rows", "", "reduce the number of rows or bound values")
			}
			for _, row := range rows.Content {
				d.Rows = append(d.Rows, p.row(t.Parent, row))
			}
		} else {
			if d.Op != "update" && d.Op != "delete" || f["rows"] != nil || (d.Op == "update") != (f["set"] != nil) {
				p.fail(node, "invalid_dml", "", "only update takes set, only insert takes rows")
			}
			if d.Op == "update" {
				d.Set = p.assignments(t.Parent, f["set"], true)
			}
			where, all := f["where"], f["all"]
			switch {
			case where != nil && all == nil:
				d.Where = p.assignments(t.Parent, where, false)
			case where == nil && all != nil && all.ShortTag() == "!!bool" && all.Value == "true":
				d.All = true
			default:
				p.fail(node, "invalid_dml_filter", "", "use where with equality conditions or all: true")
			}
			if len(d.Set)+len(d.Where) > maxDMLValues {
				p.fail(node, "too_many_parameters", "", "")
			}
		}
		out = append(out, d)
	}
	return out
}

func (p *parser) assignments(t Table, n *yaml.Node, write bool) []Assignment {
	var a []Assignment
	for _, kv := range p.pairs(n) {
		index := slices.IndexFunc(t.Columns, func(f Field) bool { return f.Source == kv[0].Value })
		if index < 0 || kv[0].ShortTag() != "!!str" {
			p.fail(kv[0], "unknown_column", "", "use the source column name")
		}
		f := t.Columns[index]
		if write && (f.Identity || f.Computed || f.RowVersion) {
			p.fail(kv[0], "generated_column", f.Source, "")
		}
		a = append(a, Assignment{Column: index, Value: p.value(f, kv[1])})
	}
	if len(a) == 0 {
		p.fail(n, "empty_dml_mapping", "", "name at least one column")
	}
	return a
}
