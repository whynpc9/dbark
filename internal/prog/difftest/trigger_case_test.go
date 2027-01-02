package difftest

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/whynpc9/dbark/internal/catalog"
)

func triggerFixture() *Trigger {
	return &Trigger{
		QualifiedName: "[dbo].[tr_lines]", Timing: "after", Level: "statement", Events: []string{"delete", "insert", "update"},
		Parent: Table{StableID: "parent", Schema: "dbo", Name: "Lines", Target: "stock", Columns: []Field{
			{Source: "id", Target: "ID", Column: catalog.Column{Ordinal: 1, Name: "id", Type: "int"}},
			{Source: "note", Target: "N", Column: catalog.Column{Ordinal: 2, Name: "note", Type: "nvarchar", MaxBytes: 100, Nullable: true}},
		}},
	}
}

func readDML(t *testing.T, tr *Trigger, text string) (dml []DML, codes []string) {
	t.Helper()
	var doc yaml.Node
	if yaml.Unmarshal([]byte("dml: "+text), &doc) != nil {
		t.Fatal("invalid test YAML")
	}
	p := parser{suite: &Suite{}, contract: &Contract{}}
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(stop); !ok {
				panic(v)
			}
		}
		for _, f := range p.suite.Findings {
			codes = append(codes, f.Code)
		}
	}()
	p.plain(&doc)
	return p.dml(tr, doc.Content[0]), nil
}

func TestTriggerDMLBindings(t *testing.T) {
	tr := triggerFixture()
	ds, codes := readDML(t, tr, `
  - op: insert
    table: dbo.Lines
    rows:
      - {id: 1, note: "'); DROP TABLE unwanted;--"}
      - {note: null, id: 2}
    affected: 2
  - {op: update, table: '[dbo].[Lines]', set: {note: 'x'}, where: {id: 2, note: null}, affected: 1}
  - {op: delete, table: dbo.Lines, all: true, affected: 2}`)
	if len(codes) > 0 || len(ds) != 3 {
		t.Fatalf("batch: %d %v", len(ds), codes)
	}
	want := []string{
		`INSERT INTO "stock" ("ID","N") VALUES (@p1,@p2),(@p3,@p4)`,
		`UPDATE "stock" SET "N"=@p1 WHERE "ID"=@p2 AND "N" IS NULL`,
		`DELETE FROM "stock"`,
	}
	values := [][]any{{int64(1), "'); DROP TABLE unwanted;--", int64(2), nil}, {"x", int64(2)}, nil}
	for i, d := range ds {
		var args []any
		got, err := tr.Statement(d, func(o Table) string { return `"` + o.Target + `"` }, func(f Field) string { return `"` + f.Target + `"` }, func(f Field, v any) string {
			if f.Column.Type == "int" {
				if _, ok := v.(int64); !ok {
					t.Fatal("integer binding")
				}
			}
			args = append(args, v)
			return "@p" + strconv.Itoa(len(args))
		})
		if err != nil || got != want[i] || !reflect.DeepEqual(args, values[i]) {
			t.Fatalf("unexpected statement or binding at %d", i)
		}
	}
	if ds, codes = readDML(t, tr, "{op: delete, table: dbo.Lines, where: {id: 2}, affected: 0}"); len(codes) > 0 || len(ds) != 1 || ds[0].Affected != 0 {
		t.Error("zero-row delete", codes)
	}
}

func TestTriggerDMLRefusals(t *testing.T) {
	tr := triggerFixture()
	for text, code := range map[string]string{
		"[]":                      "dml_count",
		"'DELETE FROM dbo.Lines'": "mapping_expected",
		"{op: insert, table: dbo.Lines, sql: 'DELETE ...'}":                                                "unknown_field",
		"{op: insert, table: dbo.Lines, rows: [{id: 2}]}":                                                  "expected_affected_rows",
		"{op: insert, table: dbo.Lines, rows: [{id: 2}], affected: 2}":                                     "insert_count_mismatch",
		"{op: insert, table: dbo.Lines, rows: [], affected: 0}":                                            "invalid_insert",
		"{op: insert, table: dbo.Lines, rows: [{id: '2'}], affected: 1}":                                   "literal_type",
		"{op: insert, table: dbo.Lines, rows: [{id: null}], affected: 1}":                                  "column_not_nullable",
		"{op: insert, table: dbo.Lines, rows: [{id: 1, id: 2}], affected: 1}":                              "duplicate_field",
		"{op: insert, table: dbo.Lines, rows: [{id: 1}], where: {id: 1}, affected: 1}":                     "invalid_insert",
		"{op: insert, table: dbo.Audit}":                                                                   "wrong_trigger_table",
		"{op: delete, table: master.dbo.Lines}":                                                            "wrong_trigger_table",
		"{op: delete, table: 'dbo.Lines;DROP'}":                                                            "wrong_trigger_table",
		"{op: truncate, table: dbo.Lines}":                                                                 "wrong_trigger_event",
		"{op: delete, table: dbo.Lines, affected: '2'}":                                                    "expected_affected_rows",
		"{op: delete, table: dbo.Lines, affected: -1}":                                                     "expected_affected_rows",
		"{op: delete, table: dbo.Lines, affected: 100001}":                                                 "expected_affected_rows",
		"{op: delete, table: dbo.Lines, affected: 1}":                                                      "invalid_dml_filter",
		"{op: delete, table: dbo.Lines, affected: 1, all: false}":                                          "invalid_dml_filter",
		"{op: delete, table: dbo.Lines, affected: 1, all: true, where: {id: 1}}":                           "invalid_dml_filter",
		"{op: delete, table: dbo.Lines, affected: 1, where: {}}":                                           "empty_dml_mapping",
		"{op: delete, table: dbo.Lines, affected: 1, where: {id: '1 OR 1=1'}}":                             "literal_type",
		"{op: delete, table: dbo.Lines, affected: 1, where: {other: null}}":                                "unknown_column",
		"{op: delete, table: dbo.Lines, affected: 1, where: {id: [1, 2]}}":                                 "literal_expected",
		"{op: update, table: dbo.Lines, affected: 1, all: true}":                                           "invalid_dml",
		"{op: update, table: dbo.Lines, set: {}, affected: 1, all: true}":                                  "empty_dml_mapping",
		"{op: update, table: dbo.Lines, set: {id: 2147483648}, affected: 1, all: true}":                    "literal_out_of_range",
		"{op: update, table: dbo.Lines, set: {id: 1, id: 1}, affected: 1, all: true}":                      "duplicate_field",
		"[" + strings.Repeat("{},", 33) + "]":                                                              "dml_count",
		"{op: insert, table: dbo.Lines, rows: [" + strings.Repeat("{id: 1},", 1001) + "], affected: 1001}": "too_many_rows",
	} {
		if _, codes := readDML(t, tr, text); !slices.Contains(codes, code) {
			t.Errorf("%s: want %s, got %v", text[:min(28, len(text))], code, codes)
		}
	}
	tr.Events = []string{"insert"}
	if _, codes := readDML(t, tr, "{op: update, table: dbo.Lines, set: {id: 3}, all: true, affected: 2}"); !slices.Contains(codes, "wrong_trigger_event") {
		t.Error("unobserved event", codes)
	}
}

func TestTriggerRequiresObservedBatch(t *testing.T) {
	tr := &Trigger{Events: []string{"update"}}
	steps := []DML{{Op: "update", Affected: 1}, {Op: "update", Affected: 1}}
	proof := triggerCoverage{}
	proof.record(steps, []int64{1, 1}, []int64{1, 1})
	if !slices.Equal(proof.reasons(tr), []string{"multirow_dml_required"}) {
		t.Fatal("two statements counted as multi-row")
	}
	multi := []DML{{Op: "update", Affected: 2}}
	for _, test := range []struct{ left, right []int64 }{
		{nil, nil}, {[]int64{1}, []int64{1}}, {[]int64{2}, []int64{1}}, {[]int64{3}, []int64{2}}, {[]int64{2, 2}, []int64{2, 2}},
	} {
		proof.record(multi, test.left, test.right)
		if len(proof.reasons(tr)) == 0 {
			t.Error("unproven multi-row statement")
		}
	}
	if checkAffected(steps, nil, true) == "" || checkAffected(steps, []int64{1}, true) != "" || checkAffected(multi, nil, false) == "" || checkAffected(multi, nil, true) != "" {
		t.Error("failed statement or skipped suffix misclassified")
	}
	proof.record(multi, []int64{2}, []int64{2})
	if len(proof.reasons(tr)) > 0 {
		t.Fatal("matching multi-row rejected")
	}
	tr.Events = append(tr.Events, "delete")
	if !slices.Equal(proof.reasons(tr), []string{"trigger_event_not_exercised"}) {
		t.Error("untested event missed")
	}
}
