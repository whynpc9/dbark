package main

import (
	"testing"

	omni "github.com/bytebase/omni/mssql/ast"
	"github.com/bytebase/omni/mssql/parser"
	h "github.com/ha1tch/tsqlparser"
	"github.com/ha1tch/tsqlparser/ast"
)

// Pin the observed candidate trees. A changed result warrants re-evaluating
// the decision against sys.computed_columns, not silently updating the CSV.
func TestTSQLCandidateTrees(t *testing.T) {
	const decimal = "123456789012345678901234567890.12345678"
	const sql = "SELECT -qty * id, " + decimal
	a, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	items := a.Items[0].(*omni.SelectStmt).TargetList.Items
	mul := items[0].(*omni.ResTarget).Val.(*omni.BinaryExpr)
	if mul.Op != omni.BinOpMul || mul.Left.(*omni.UnaryExpr).Op != omni.UnaryMinus || items[1].(*omni.ResTarget).Val.(*omni.Literal).Str != decimal {
		t.Fatal("Omni grouping or decimal representation changed")
	}
	b, errs := h.Parse(sql)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	cols := b.Statements[0].(*ast.SelectStatement).Columns
	product := cols[0].Expression.(*ast.InfixExpression)
	literal := cols[1].Expression.(*ast.FloatLiteral)
	if product.Operator != "*" || product.Left.(*ast.PrefixExpression).Operator != "-" || literal.Token.Literal != decimal {
		t.Fatal("tsqlparser grouping or decimal token changed")
	}
	t.Logf("Both T-SQL trees have (-qty)*id. tsqlparser numeric Value=%v, Token.Literal=%s", literal.Value, literal.Token.Literal)
}
