package plan_test

import (
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
)

func TestSandboxTableDiffersOnlyInItsNamespace(t *testing.T) {
	p := build(t, []catalog.Object{basicTable("Orders")}, nil)
	e := p.Objects[0]
	want, err := p.CreateTable(e)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.SandboxTable(e, "BOX")
	if err != nil || got != strings.ReplaceAll(want, `"`+p.Target.Namespace+`"`, `"BOX"`) || strings.Contains(got, p.Target.Namespace) {
		t.Fatal(got, err)
	}
	for _, namespace := range []string{"", p.Target.Namespace} {
		if _, err := p.SandboxTable(e, namespace); err == nil {
			t.Errorf("accepted namespace %q", namespace)
		}
	}
	e.Kind = "view"
	if _, err := p.SandboxTable(e, "BOX"); err == nil {
		t.Error("accepted a view")
	}
}

func TestRoutineTypesFollowTheColumnRules(t *testing.T) {
	p := build(t, []catalog.Object{basicTable("t")}, nil)
	for want, c := range map[string]catalog.Column{
		"INT":           {Type: "int", MaxBytes: 4, Precision: 10},
		"DECIMAL(19,4)": {Type: "decimal", MaxBytes: 9, Precision: 19, Scale: 4},
		"VARCHAR(60)":   {Type: "nvarchar", MaxBytes: 40},
		"VARCHAR(30)":   {Type: "varchar", MaxBytes: 10},
		"VARCHAR(15)":   {Type: "nchar", MaxBytes: 10},
		"VARCHAR(12)":   {Type: "char", MaxBytes: 4},
		"":              {Type: "sql_variant", MaxBytes: 8016},
	} {
		c.Ordinal, c.Name = 1, "x"
		if got, ok := p.RoutineType(c); got.Target != want || ok != (want != "") {
			t.Errorf("%s: %+v", c.Type, got)
		}
	}
	tiny, ok := p.RoutineType(catalog.Column{Ordinal: 1, Name: "x", Type: "tinyint", MaxBytes: 1, Precision: 3})
	if !ok || strings.Contains(tiny.Target, "CHECK") || !strings.Contains(strings.Join(tiny.Behavior, " "), "range_not_enforced") {
		t.Errorf("tinyint: %+v", tiny)
	}
	p.Target.Kind = "kingbasees"
	if _, ok := p.RoutineType(catalog.Column{Ordinal: 1, Name: "x", Type: "int", MaxBytes: 4, Precision: 10}); ok {
		t.Error("another route used the DM8 rules")
	}
}
