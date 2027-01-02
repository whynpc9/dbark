package lint

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
)

// DM8Rules changes whenever a file could get another verdict.
const DM8Rules = "prog_lint_dm8_v5"

// A function is callable only if it is listed here and the live server
// exported it. The export alone contains names that change parameters, stop
// sessions, sleep or reach files and the network. Everything here computes a
// value from its arguments or reads the clock.
var dm8Safe = set(`abs ceil ceiling floor round trunc truncate mod power sqrt exp ln log log10 sign greatest least sin cos tan asin acos atan atan2 pi radians degrees
	length char_length character_length len lengthb octet_length substr substring substrb upper lower ltrim rtrim trim lpad rpad replace translate
	instr instrb locate position concat left right reverse repeat space stuff ascii chr char initcap difference soundex
	coalesce nvl nvl2 nullif ifnull isnull decode cast extract to_char to_date to_number to_timestamp rawtohex hextoraw
	count sum avg min max stddev variance listagg row_number rank dense_rank ntile lag lead first_value last_value
	dateadd datediff datepart add_months add_days months_between last_day next_day year month day hour minute second dayofweek dayofyear quarter week
	current_timestamp current_date sysdate systimestamp localtimestamp getdate curdate now bitand`)

// dm8Clocks are the members of dm8Safe that do not depend on arguments only.
var dm8Clocks = set("current_timestamp current_date sysdate systimestamp localtimestamp getdate curdate now")

func dm8ReadsClock(sql []byte) (found bool) {
	l := &lexer{s: string(sql)}
	defer func() {
		// Text that cannot be read might read a clock.
		if r := recover(); r != nil {
			if _, ok := r.(stop); !ok {
				panic(r)
			}
			found = true
		}
	}()
	l.tokens()
	for i := range l.out {
		if dm8ClockAt(l.out, i) {
			return true
		}
	}
	return false
}

func dm8ClockAt(tokens []token, i int) bool {
	t := tokens[i]
	name := strings.ToLower(t.key)
	return t.kind == word && dm8Clocks[name] && (i == 0 || !tokens[i-1].is(".")) && (dm8Niladic[name] || tokens[i+1].is("("))
}

var dm8Aggregates = set("count sum avg min max stddev variance listagg")
var dm8Windows = set("row_number rank dense_rank ntile lag lead first_value last_value")

// dm8Niladic may be written without parentheses.
var dm8Niladic = set("current_timestamp current_date sysdate systimestamp localtimestamp curdate")

// dm8DateParts are keywords in the first argument of the date functions.
var dm8DateParts = set("YEAR QUARTER MONTH DAY DAYOFYEAR WEEK WEEKDAY HOUR MINUTE SECOND MILLISECOND")
var dm8DateFunctions = set("dateadd datediff datepart")

// dm8Hints suggests the usual replacement for common SQL Server names.
var dm8Hints = map[string]string{
	"charindex": "use LOCATE or INSTR", "datalength": "use LENGTHB and check the encoding", "convert": "use CAST",
	"try_convert": "no equivalent without an exception handler", "try_cast": "no equivalent without an exception handler", "format": "use TO_CHAR",
	"iif": "use CASE", "choose": "use CASE", "eomonth": "use LAST_DAY", "sysdatetime": "use SYSTIMESTAMP", "getutcdate": "state the time zone explicitly",
	"replicate": "use REPEAT", "string_agg": "use LISTAGG", "square": "use POWER", "patindex": "no direct equivalent", "str": "use TO_CHAR",
	"dbms_sql": "dynamic SQL is not allowed", "scope_identity": "not available in a function",
}

func dm8Allowed(f Functions) []string {
	out := []string{}
	if f == nil {
		return out
	}
	for name := range dm8Safe {
		if f.Has(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// dm8Reserved cannot be used as plain names. It covers the words of this
// grammar, so that a missing delimiter never turns a keyword into a name.
var dm8Reserved = set(`ALL ALTER AND ANY AS ASC AUTHID BEGIN BETWEEN BY CALL CASE CLOSE COMMIT CONNECT CONSTANT CONTINUE CREATE CURSOR DECLARE DEFAULT DELETE
	DESC DISTINCT DROP ELSE ELSEIF ELSIF END EXCEPT EXCEPTION EXEC EXECUTE EXISTS EXIT FETCH FOR FROM FULL FUNCTION GOTO GRANT GROUP HAVING IF IMMEDIATE IN INNER
	INSERT INTERSECT INTO IS JOIN LEFT LIKE LIMIT LOOP MERGE MINUS NATURAL NOT NULL OFFSET ON OPEN OR ORDER OUT OUTER OVER PARTITION PRAGMA PRINT PROCEDURE RAISE
	RENAME REPEAT REPLACE RETURN RETURNS REVOKE RIGHT ROLLBACK SAVEPOINT SELECT SET THEN TO TOP TRIGGER TRUNCATE UNION UNTIL UPDATE USING VALUES WHEN WHERE WHILE WITH CROSS`)

// dm8Exceptions are the predefined names with a measured or documented code.
var dm8Exceptions = set("NO_DATA_FOUND TOO_MANY_ROWS ZERO_DIVIDE DUP_VAL_ON_INDEX INVALID_CURSOR OTHERS")

func dm8Header(t progctx.Target) string {
	if t.Kind != inventory.Procedure && (t.Kind != inventory.ScalarFunction || t.Returns == nil) {
		return ""
	}
	var args []string
	for _, p := range t.Parameters {
		a := quoteName(p.Name) + " "
		if p.Mode == "inout" {
			a += "IN OUT "
		}
		a += p.Type
		if p.HasDefault {
			a += " DEFAULT <value>"
		}
		args = append(args, a)
	}
	list := ""
	if len(args) > 0 {
		list = "(" + strings.Join(args, ", ") + ")"
	}
	if t.Kind == inventory.Procedure {
		return "CREATE PROCEDURE " + t.Quoted + list + " AS"
	}
	return "CREATE FUNCTION " + t.Quoted + list + " RETURN " + t.Returns.Type + " AS"
}

func quoteName(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
