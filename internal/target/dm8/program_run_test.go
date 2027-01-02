//go:build dm8

package dm8

import (
	"sync/atomic"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
)

func TestProgramValuesAreStrict(t *testing.T) {
	for _, c := range []struct {
		typ string
		raw any
		ok  bool
	}{
		{"int", int64(1), true}, {"int", "1", false}, {"decimal", "1.50", true}, {"decimal", 1.5, false}, {"float", 1.5, true}, {"float", "1.5", false},
		{"nvarchar", "", true}, {"nvarchar", []byte("a"), false}, {"uniqueidentifier", make([]byte, 16), true}, {"uniqueidentifier", "x", false}, {"bit", int64(1), true}, {"bit", int64(2), false},
	} {
		v, err := programValue(difftest.Field{Column: catalog.Column{Type: c.typ}}, c.raw)
		if (err == nil) != c.ok || c.ok && v == nil {
			t.Errorf("%s %v: %v %v", c.typ, c.raw, v, err)
		}
		if v, err := programValue(difftest.Field{Column: catalog.Column{Type: c.typ}}, nil); v != nil || err != nil {
			t.Errorf("%s: NULL became %v %v", c.typ, v, err)
		}
	}
}

func TestProgramErrorCategories(t *testing.T) {
	for code, want := range map[string]string{"-6103": difftest.DivideZero, "-6111": difftest.Conversion, "-6102": difftest.Overflow, "-6108": difftest.Truncation, "-7065": difftest.NoData,
		"-3306": difftest.Constraint, "-6602": difftest.Constraint, "-6604": difftest.Constraint, "-6607": difftest.Constraint, "-6609": difftest.Constraint,
		"-6608": difftest.OtherError,
		"-7046": difftest.Cardinality, "-20001": difftest.UserRaised, "-20999": difftest.UserRaised, "-21000": difftest.OtherError, "-5504": difftest.Permission, "-2007": difftest.OtherError} {
		if got := programCategory(code); got != want {
			t.Errorf("%s is %s", code, got)
		}
	}
}

// A hidden status is reported once. A lost connection stays an error.
func TestRefusedWarningBecomesAFailure(t *testing.T) {
	box := &programTrial{box: &programBox{endpoint: endpoint{refused: new(atomic.Int32)}}}
	if box.warning() != nil {
		t.Fatal("no warning arrived")
	}
	box.box.refused.Store(101)
	if f := box.warning(); f == nil || f.Code != "warning 101" || f.Category != difftest.OtherError {
		t.Fatal(f)
	}
	if box.warning() != nil {
		t.Fatal("reported twice")
	}
}
