package difftest

import (
	"errors"
	"slices"
	"strings"
)

var ErrDML = errors.New("DML outside the trigger fixture contract")

// Statement renders one statement, including every row of an INSERT.
// Adapters supply quoted plan identifiers and typed parameter markers.
// No callback receives any SQL text from the case.
func (t *Trigger) Statement(d DML, relation func(Table) string, column func(Field) string, bind func(Field, any) string) (string, error) {
	if t == nil || t.Parent.StableID == "" || len(t.Parent.Columns) == 0 || !slices.Contains(t.Events, d.Op) {
		return "", ErrDML
	}
	name := relation(t.Parent)
	fields := t.Parent.Columns
	if name == "" || slices.ContainsFunc(fields, func(f Field) bool { return f.Computed || f.Identity || f.RowVersion }) {
		return "", ErrDML
	}
	if d.Op == "insert" {
		if len(d.Rows) == 0 || len(d.Rows) > maxRows || len(d.Rows)*len(fields) > maxDMLValues ||
			int64(len(d.Rows)) != d.Affected || d.All || len(d.Set)+len(d.Where) != 0 {
			return "", ErrDML
		}
		var cols, rows []string
		for _, f := range fields {
			cols = append(cols, column(f))
		}
		for _, row := range d.Rows {
			if len(row) != len(fields) {
				return "", ErrDML
			}
			var marks []string
			for i, v := range row {
				marks = append(marks, bind(fields[i], v))
			}
			rows = append(rows, "("+strings.Join(marks, ",")+")")
		}
		return "INSERT INTO " + name + " (" + strings.Join(cols, ",") + ") VALUES " + strings.Join(rows, ","), nil
	}
	if len(d.Rows) > 0 || (len(d.Where) > 0) == d.All || len(d.Set)+len(d.Where) > maxDMLValues {
		return "", ErrDML
	}
	var text string
	if d.Op == "update" && len(d.Set) > 0 {
		text = "UPDATE " + name + " SET "
	} else if d.Op == "delete" && len(d.Set) == 0 {
		text = "DELETE FROM " + name
	} else {
		return "", ErrDML
	}
	for i, list := range [][]Assignment{d.Set, d.Where} {
		var terms []string
		for _, a := range list {
			if a.Column < 0 || a.Column >= len(fields) {
				return "", ErrDML
			}
			f := fields[a.Column]
			col := column(f)
			if i == 1 && a.Value == nil {
				terms = append(terms, col+" IS NULL")
			} else {
				terms = append(terms, col+"="+bind(f, a.Value))
			}
		}
		if i == 0 {
			text += strings.Join(terms, ",")
		} else if len(terms) > 0 {
			text += " WHERE " + strings.Join(terms, " AND ")
		}
	}
	return text, nil
}

// An error can only end the last statement. Accepting an earlier error
// would let it hide the remaining DML. A failed statement has no count.
func checkAffected(batch []DML, actual []int64, failed bool) string {
	n := len(batch)
	if failed {
		n--
	}
	if len(batch) == 0 || len(actual) != n {
		return "incomplete_dml"
	}
	for i, v := range actual {
		if v < 0 || v != batch[i].Affected {
			return "affected_rows_differ"
		}
	}
	return ""
}

// triggerCoverage receives only equal, successful executions. The largest
// individual count matters. Two one-row statements prove no batching.
type triggerCoverage map[string]int64

func (c triggerCoverage) record(batch []DML, left, right []int64) {
	if checkAffected(batch, left, false) != "" || !slices.Equal(left, right) {
		return
	}
	for i, n := range left {
		c[batch[i].Op] = max(c[batch[i].Op], n)
	}
}

func (c triggerCoverage) reasons(t *Trigger) []string {
	multi, missing := false, false
	for _, op := range t.Events {
		missing = missing || c[op] < 1
		multi = multi || c[op] >= 2
	}
	var reasons []string
	if !multi {
		reasons = append(reasons, "multirow_dml_required")
	}
	if missing {
		reasons = append(reasons, "trigger_event_not_exercised")
	}
	return reasons
}

// ExecuteDML records only successfully completed statements. A database
// error ends the batch and is compared with the other side's error, state
// and transaction witness. Conversion or observation failures invalidate it.
func ExecuteDML(batch []DML, e *Effects, run func(DML) (int64, error)) error {
	if len(batch) == 0 || len(batch) > maxStatements || len(e.Affected) > 0 {
		return ErrDML
	}
	for _, d := range batch {
		n, err := run(d)
		if err != nil {
			return err
		}
		if n < 0 || n > MaxRows {
			return ErrDML
		}
		e.Affected = append(e.Affected, n)
	}
	return nil
}
