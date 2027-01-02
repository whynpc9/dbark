package plan

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

type viewValue struct {
	sql string
	col catalog.Column
}

func typed(sql, kind string) viewValue { return viewValue{sql, catalog.Column{Type: kind}} }

func integer(c catalog.Column) bool {
	switch c.Type {
	case "tinyint", "smallint", "int", "bigint":
		return true
	}
	return false
}

func decimal(c catalog.Column) bool     { return c.Type == "decimal" || c.Type == "numeric" }
func exactNumber(c catalog.Column) bool { return integer(c) || decimal(c) }
func varchar(c catalog.Column) bool     { return c.Type == "varchar" || c.Type == "nvarchar" }

func sameViewType(a, b catalog.Column) bool {
	if decimal(a) && decimal(b) {
		return a.Precision == b.Precision && a.Scale == b.Scale
	}
	if a.Type != b.Type || a.Postgres != nil && b.Postgres != nil && (a.Postgres.Modifier != b.Postgres.Modifier || a.Collation != b.Collation) {
		return false
	}
	switch a.Type {
	case "character varying", "varchar", "nvarchar", "char", "nchar", "binary", "varbinary":
		return a.MaxBytes == b.MaxBytes && (a.Collation == "" || b.Collation == "" || a.Collation == b.Collation)
	}
	return true
}

func (b *viewBinder) condition(e *sqlsyntax.Expr) string {
	v := b.expr(e)
	if v.col.Type != "predicate" {
		b.fail(e.Span, e.Kind, "predicate_type")
	}
	return v.sql
}

func (b *viewBinder) expr(e *sqlsyntax.Expr) viewValue {
	if b.failure != nil {
		return viewValue{}
	}
	v := b.evaluate(e)
	if len(v.sql) > 1<<17 {
		b.fail(e.Span, e.Kind, "expression_size")
		return viewValue{}
	}
	if v.sql == "" {
		b.fail(e.Span, e.Kind, "expression_type")
	}
	return v
}

// Operators originate in the grammar. Types below come from the catalog or
// a checked rule, never from the spelling of an output column in an override.
func (b *viewBinder) evaluate(e *sqlsyntax.Expr) viewValue {
	if IsOceanBase(b.plan.Rules) {
		// Admit only fields and predicates whose operators and result types
		// agree. In particular / and || have different MySQL semantics.
		switch e.Kind {
		case "column", "number", "is_null":
		case "unary":
			if e.Text != "NOT" {
				return viewValue{}
			}
		case "binary":
			switch e.Text {
			case "AND", "OR", "=", "<", ">", "<=", ">=", "<>", "!=":
			default:
				return viewValue{}
			}
		default:
			return viewValue{}
		}
	}
	switch e.Kind {
	case "call":
		name, ok := b.calls[e]
		if !ok {
			return viewValue{}
		}
		args := make([]string, len(e.Args))
		for i, a := range e.Args {
			v := b.expr(a)
			if v.col.Type != "int" {
				return viewValue{}
			}
			args[i] = v.sql
		}
		return typed(name+"("+strings.Join(args, ",")+")", "int")
	case "column":
		f := b.fields[e][0]
		if viewType(f.col) {
			return viewValue{f.sql, f.col}
		}
	case "number":
		if _, err := strconv.ParseInt(e.Text, 10, 32); err == nil {
			return typed(e.Text, "int")
		}
		if whole, frac, ok := strings.Cut(e.Text, "."); ok && len(whole)+len(frac) <= 38 {
			return viewValue{e.Text, catalog.Column{Type: "decimal", Precision: max(1, len(strings.TrimLeft(whole, "0"))+len(frac)), Scale: len(frac)}}
		}
	case "null":
		return typed("NULL", "null")
	case "string", "national_string":
		// No user-supplied SQL is interpolated, including in forged artifacts.
		switch e.Text {
		case "", " ", "-", "/", ":", ".", ",", "_":
		default:
			return viewValue{}
		}
		col := catalog.Column{Type: "varchar", MaxBytes: max(1, len(e.Text))}
		if e.Kind == "national_string" {
			col.Type = "nvarchar"
			col.MaxBytes *= 2
		}
		return viewValue{"'" + e.Text + "'", col}
	case "unary":
		v := b.expr(e.Args[0])
		if e.Text == "NOT" && v.col.Type == "predicate" {
			return typed("(NOT "+v.sql+")", "predicate")
		}
		if e.Text != "NOT" && integer(v.col) && v.col.Type != "tinyint" {
			return typed("("+e.Text+" "+v.sql+")", v.col.Type)
		}
	case "is_null":
		v := b.expr(e.Args[0])
		if v.col.Type != "predicate" {
			return typed("("+v.sql+" "+e.Text+")", "predicate")
		}
	case "binary":
		return b.binary(e, b.expr(e.Args[0]), b.expr(e.Args[1]))
	case "aggregate":
		return b.aggregate(e)
	case "case":
		return b.caseValue(e)
	case "cast":
		v := b.expr(e.Args[0])
		kind := strings.ToLower(e.Text)
		if kind == "integer" {
			kind = "int"
		}
		if integer(catalog.Column{Type: kind}) && (integer(v.col) || v.col.Type == "null") {
			return castView(v.sql, kind)
		}
		if kind == "date" && v.col.Type == "date" {
			return v
		}
		// Widening exact numeric casts need no rounding or scale truncation.
		if strings.HasPrefix(kind, "decimal(") || strings.HasPrefix(kind, "numeric(") {
			var p, s int
			if _, err := fmt.Sscanf(kind[strings.IndexByte(kind, '('):], "(%d,%d)", &p, &s); err == nil && exactNumber(v.col) && s >= v.col.Scale && p-s >= integerDigits(v.col) {
				return viewValue{fmt.Sprintf("CAST(%s AS DECIMAL(%d,%d))", v.sql, p, s), catalog.Column{Type: "decimal", Precision: p, Scale: s}}
			}
		}
	}
	return viewValue{}
}

func integerDigits(c catalog.Column) int {
	switch c.Type {
	case "tinyint":
		return 3
	case "smallint":
		return 5
	case "int":
		return 10
	case "bigint":
		return 19
	}
	return c.Precision - c.Scale
}

func castView(s, kind string) viewValue {
	return typed("CAST("+s+" AS "+strings.ToUpper(kind)+")", kind)
}

func comparableView(a, b catalog.Column) bool {
	return integer(a) && integer(b) || decimal(a) && sameViewType(a, b) || a.Type == "date" && b.Type == "date"
}

func (b *viewBinder) binary(e *sqlsyntax.Expr, l, r viewValue) viewValue {
	op := e.Text
	a, z := l.col, r.col
	sql := "(" + l.sql + " " + op + " " + r.sql + ")"
	switch op {
	case "AND", "OR":
		if a.Type == "predicate" && z.Type == "predicate" {
			return typed(sql, "predicate")
		}
	case "=", "<", ">", "<=", ">=", "<>", "!=":
		if comparableView(a, z) {
			return typed(sql, "predicate")
		}
	case "+", "||":
		if varchar(a) && varchar(z) && (!b.manual && op == "+" || b.manual && op == "||") {
			if a.Type != z.Type || a.Collation != "" && z.Collation != "" && a.Collation != z.Collation || a.MaxBytes <= 0 || z.MaxBytes <= 0 || a.MaxBytes+z.MaxBytes > 8000 {
				b.fail(e.Span, op, "concatenation_conversion")
				return viewValue{}
			}
			a.MaxBytes += z.MaxBytes
			a.Nullable = a.Nullable || z.Nullable
			if a.Collation == "" {
				a.Collation = z.Collation
			}
			// Native DM concatenation treats NULL as empty. SQL Server propagates
			// it, and truncates overlong non-MAX expressions (rejected above).
			return viewValue{"(CASE WHEN " + l.sql + " IS NULL OR " + r.sql + " IS NULL THEN NULL ELSE (" + l.sql + " || " + r.sql + ") END)", a}
		}
		if op != "+" {
			break
		}
		fallthrough
	case "-", "*", "/", "%":
		if integer(a) && integer(z) {
			kind := "int"
			if a.Type == "bigint" || z.Type == "bigint" {
				kind = "bigint"
			} else if a.Type != "int" && z.Type != "int" {
				break
			}
			// Both operands must remain integral: native DM truncates signed
			// integral division toward zero, while decimal division does not.
			return castView(sql, kind)
		}
	}
	b.fail(e.Span, op, "implicit_conversion_or_collation")
	return viewValue{}
}

func (b *viewBinder) aggregate(e *sqlsyntax.Expr) viewValue {
	arg := e.Args[0]
	if b.plan.Rules == PostgresDM8Rules {
		if arg.Kind == "star" && e.Text == "COUNT" {
			return castView("COUNT(*)", "bigint")
		}
		if arg.Kind != "star" {
			v := b.expr(arg)
			sql := e.Text + "(" + v.sql + ")"
			switch {
			case e.Text == "COUNT":
				return castView(sql, "bigint")
			case e.Text == "SUM" && (v.col.Type == "int" || v.col.Type == "smallint"):
				return castView("SUM(CAST("+v.sql+" AS BIGINT))", "bigint")
			case (e.Text == "MIN" || e.Text == "MAX") && integer(v.col):
				return viewValue{sql, v.col}
			}
		}
		b.fail(e.Span, e.Text, "aggregate_semantics")
		return viewValue{}
	}
	if b.plan.Rules == KingbaseStructureRules {
		if arg.Kind == "star" {
			if e.Text == "COUNT" {
				return typed("COUNT(*)", "bigint")
			}
			b.fail(e.Span, e.Text, "aggregate_semantics")
			return viewValue{}
		}
		v := b.expr(arg)
		sql := e.Text + "(" + v.sql + ")"
		switch {
		case e.Text == "COUNT":
			return typed(sql, "bigint")
		case (e.Text == "MIN" || e.Text == "MAX") && integer(v.col):
			return viewValue{sql, v.col}
		case e.Text == "SUM" && (v.col.Type == "int" || v.col.Type == "smallint"):
			return typed(sql, "bigint")
		case (e.Text == "SUM" || e.Text == "AVG") && exactNumber(v.col):
			return typed(sql, "numeric")
		}
		b.fail(e.Span, e.Text, "aggregate_semantics")
		return viewValue{}
	}
	if arg.Kind == "star" {
		return castView("COUNT(*)", "int")
	}
	v := b.expr(arg)
	sql := e.Text + "(" + v.sql + ")"
	switch e.Text {
	case "COUNT":
		return castView(sql, "int")
	case "MIN", "MAX":
		if exactNumber(v.col) || v.col.Type == "date" {
			return viewValue{sql, v.col}
		}
	case "SUM", "AVG":
		if integer(v.col) {
			kind := "int"
			if v.col.Type == "bigint" {
				kind = "bigint"
			}
			total := castView("SUM("+v.sql+")", kind)
			if e.Text == "SUM" {
				return total
			}
			// CAST(AVG(...)) rounds on DM8. Divide the checked integral sum by
			// the non-NULL count, including the all-NULL / empty input case.
			return castView("("+total.sql+" / NULLIF(COUNT("+v.sql+"), 0))", kind)
		}
		if decimal(v.col) && e.Text == "SUM" {
			v.col.Precision = 38
			return viewValue{fmt.Sprintf("CAST(%s AS DECIMAL(38,%d))", sql, v.col.Scale), v.col}
		}
	}
	b.fail(e.Span, e.Text, "aggregate_semantics")
	return viewValue{}
}

func (b *viewBinder) caseValue(e *sqlsyntax.Expr) viewValue {
	var out strings.Builder
	out.WriteString("(CASE")
	var base viewValue
	result := catalog.Column{Type: "null"}
	for _, arm := range e.Args {
		var val viewValue
		switch arm.Kind {
		case "when":
			test := b.expr(arm.Args[0])
			if base.sql == "" && test.col.Type != "predicate" || base.sql != "" && !comparableView(base.col, test.col) {
				b.fail(arm.Span, "WHEN", "case_condition")
				return viewValue{}
			}
			out.WriteString(" WHEN " + test.sql + " THEN ")
			val = b.expr(arm.Args[1])
		case "else":
			out.WriteString(" ELSE ")
			val = b.expr(arm.Args[0])
		default:
			base = b.expr(arm)
			out.WriteString(" " + base.sql)
			continue
		}
		if result.Type == "null" {
			result = val.col
		} else if val.col.Type != "null" && !sameViewType(result, val.col) {
			b.fail(arm.Span, "CASE", "case_result_conversion")
			return viewValue{}
		}
		out.WriteString(val.sql)
	}
	out.WriteString(" END)")
	if result.Type == "null" || result.Type == "predicate" {
		return viewValue{}
	}
	return viewValue{out.String(), result}
}
