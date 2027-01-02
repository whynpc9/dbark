package outline

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// env is the context of a token range. ctes lists the visible CTE names.
type env struct {
	arm   *arm
	ctes  *scope
	depth int
	ddl   bool // column definitions, where "name (" is rarely a call
	cast  bool // AS introduces a type, not an alias
}

type scope struct {
	name  string
	outer *scope
}

func (s *scope) has(name string) bool {
	for ; s != nil; s = s.outer {
		if s.name == name {
			return true
		}
	}
	return false
}

// query is the state of one parenthesis level.
type query struct {
	verb, clause string
	insert       bool // ON CONFLICT may follow INSERT ... SELECT
	// T-SQL UPDATE and DELETE may name an alias that FROM defines later.
	target  int // index into Accesses, plus one
	aliases map[string]Access
}

var (
	// Words that cannot start a name or a call in either dialect.
	reserved = set(`AND OR NOT IN EXISTS ANY ALL SOME VALUES SELECT FROM WHERE ON USING AS BY HAVING ORDER GROUP
		UNION EXCEPT INTERSECT CASE WHEN THEN ELSE END INTO JOIN BETWEEN LIKE ILIKE SIMILAR IS NULL DISTINCT WITH
		UNIQUE CHECK DEFAULT PRIMARY FOREIGN REFERENCES TABLE RETURNING LATERAL ARRAY ROW DO CONSTRAINT COLLATE
		FOR INNER OUTER CROSS FULL NATURAL FETCH TRUE FALSE ASC DESC CREATE`)
	reservedTSQL = set(`TOP OPTION PIVOT UNPIVOT TABLESAMPLE OVER IDENTITY SET OUTPUT APPLY ESCAPE OF IF WHILE RETURN
		PRINT RAISERROR DECLARE EXEC EXECUTE PROCEDURE FUNCTION TRIGGER VIEW INDEX KEY INSERT DELETE MERGE PERCENT WAITFOR`)
	reservedPG = set(`LIMIT OFFSET WINDOW ONLY SYMMETRIC ASYMMETRIC VARIADIC TABLESAMPLE SETOF`)
	// Words that end a table reference instead of naming an alias.
	notAlias = set(`LEFT RIGHT SET WHERE WHEN MATCHED OVERRIDING HASH LOOP REMOTE TABLESAMPLE RETURN QUERY LIMIT OFFSET WINDOW
		PIVOT UNPIVOT OPTION OUTPUT APPLY`)
	// Type names with a length or precision look like calls.
	sizedTypes = set(`VARCHAR NVARCHAR CHAR NCHAR VARBINARY BINARY DECIMAL NUMERIC DEC FLOAT DATETIME2 TIME DATETIMEOFFSET
		CHARACTER BPCHAR BIT VARBIT TIMESTAMP TIMESTAMPTZ TIMETZ INTERVAL VARYING VECTOR`)
	casts       = set(`CAST TRY_CAST TREAT PARSE TRY_PARSE XMLSERIALIZE XMLCAST`)
	niladicTSQL = set(`CURRENT_TIMESTAMP CURRENT_DATE CURRENT_USER SESSION_USER SYSTEM_USER USER`)
	niladicPG   = set(`CURRENT_TIMESTAMP CURRENT_DATE CURRENT_TIME LOCALTIME LOCALTIMESTAMP CURRENT_USER CURRENT_ROLE
		CURRENT_CATALOG CURRENT_SCHEMA SESSION_USER SYSTEM_USER USER`)
	keywordFunctions = set(`COALESCE NULLIF GREATEST LEAST EXTRACT GROUPING NORMALIZE OVERLAY POSITION SUBSTRING TRIM
		XMLCONCAT XMLELEMENT XMLEXISTS XMLFOREST XMLPARSE XMLPI XMLROOT XMLTABLE JSON_TABLE JSON_EXISTS JSON_VALUE JSON_QUERY
		JSON_OBJECT JSON_ARRAY JSON_OBJECTAGG JSON_ARRAYAGG JSON_SCALAR JSON_SERIALIZE MERGE_ACTION`)
	tableHints = set(`NOLOCK READUNCOMMITTED UPDLOCK HOLDLOCK ROWLOCK TABLOCK TABLOCKX PAGLOCK READPAST READCOMMITTED
		READCOMMITTEDLOCK REPEATABLEREAD SERIALIZABLE XLOCK NOWAIT INDEX FASTFIRSTROW SNAPSHOT NOEXPAND FORCESEEK FORCESCAN`)
	// Text passed to these becomes SQL or an operating system command.
	dynamicProcedures = set(`SP_EXECUTESQL SP_EXECUTE SP_PREPARE SP_PREPEXEC SP_PREPEXECRPC SP_CURSOROPEN SP_CURSORPREPARE
		SP_CURSORPREPEXEC SP_CURSOREXECUTE SP_MSFOREACHTABLE SP_MSFOREACHDB SP_MSFOREACH_WORKER SP_SEND_DBMAIL
		SP_ADD_JOBSTEP SP_UPDATE_JOBSTEP SP_EXECUTE_REMOTE SP_EXECUTE_EXTERNAL_SCRIPT SP_DESCRIBE_FIRST_RESULT_SET
		SP_DESCRIBE_UNDECLARED_PARAMETERS XP_CMDSHELL XP_EXECRESULTSET XP_SQLAGENT_ENUM_JOBS`)
	dynamicFunctions = set(`QUERY_TO_XML QUERY_TO_XMLSCHEMA QUERY_TO_XML_AND_XMLSCHEMA DBLINK DBLINK_EXEC DBLINK_OPEN
		DBLINK_SEND_QUERY CROSSTAB CROSSTAB2 CROSSTAB3 CROSSTAB4 CROSSTABN CROSSTAB_HASH CONNECTBY TS_STAT TS_REWRITE
		CURSOR_TO_XML CURSOR_TO_XMLSCHEMA`)
	remoteQueries = set(`OPENQUERY OPENROWSET OPENDATASOURCE`)
)

func (b *builder) reserved(key string) bool {
	return reserved[key] || b.pg() && reservedPG[key] || !b.pg() && reservedTSQL[key]
}

// level walks one parenthesis level. It tracks just enough SQL to tell table
// references, calls, aliases and types apart. When unsure it reports a call:
// an extra entry can be dismissed later, a missing one cannot be noticed.
func (b *builder) level(i, j int, e env, q *query) {
	if e.depth++; e.depth > maxDepth {
		b.problem("depth_limit", i, j)
		return
	}
	if b.is(i-1, "(") {
		b.seen[i-1] = true
	}
	first, brackets := i, 0
	for last := i - 1; i < j; {
		i = max(i, last+1) // always advance, whatever the input
		if last = i; i >= j {
			break
		}
		t := b.toks[i]
		b.seen[i] = true
		if t.Kind == sqlsyntax.TokenQuoted || t.Kind == sqlsyntax.TokenVariable || t.Kind == sqlsyntax.TokenWord && t.Key == "" {
			i = b.reference(i, j, e, q)
			continue
		}
		start := i == first
		first = -1
		switch t.Key {
		case "":
			i++
		case "(":
			b.level(i+1, b.match[i], e.inner(), &query{})
			i = b.group(i, j)
		case ";":
			// Only unparsed regions contain several statements.
			*q = query{}
			first = i + 1
			i++
		case "[", "]": // array constructors and subscripts in PostgreSQL
			if brackets++; t.Key == "]" {
				brackets = max(0, brackets-2)
			}
			i++
		case ",":
			i++
			if q.clause == "FROM" && brackets == 0 {
				i = b.source(i, j, e, q)
			}
		case "::":
			if i++; b.pg() {
				i = b.typeName(i, j)
			}
		case "WITH":
			switch {
			case b.cteAt(i):
				i = b.with(i+1, j, &e)
				first = i
			case b.is(i+1, "("):
				i = b.list(i+1, j)
			default:
				i++
				if b.is(i, "ORDINALITY") {
					i++
				}
			}
		case "SELECT":
			q.verb, q.clause = "SELECT", "SELECT"
			i++
		case "GET":
			// GET CONVERSATION GROUP reads and locks a group without
			// consuming messages. It may also appear inside WAITFOR (...).
			if b.pg() || !start || i+1 >= j || !b.is(i+1, "CONVERSATION") {
				i = b.reference(i, j, e, q)
				continue
			}
			if i+5 >= j || !b.is(i+2, "GROUP") || b.kind(i+3) != sqlsyntax.TokenVariable || !b.is(i+4, "FROM") {
				b.problem("unrecognized_statement", i, j)
				i++
				continue
			}
			name, next := b.name(i+5, j)
			if len(name) == 0 || len(name) > 3 || b.is(next-1, ".") || b.kind(next-1) == sqlsyntax.TokenVariable {
				b.problem("unrecognized_statement", i, j)
			} else {
				b.access(Access{Mode: "read", Op: "get_conversation_group", Kind: "relation", Name: name}, i+5, next, e)
			}
			i = next
		case "RECEIVE":
			// It removes messages from a queue, also inside WAITFOR (...).
			if b.pg() || !start || b.find(i, j, "FROM") == j {
				i = b.reference(i, j, e, q)
				continue
			}
			q.verb, q.clause = "RECEIVE", ""
			i++
		case "UNION", "EXCEPT", "INTERSECT":
			q.clause = ""
			i++
		case "EXPLAIN", "PREPARE":
			k := b.wrapped(i, j)
			if !b.pg() || !start || k == i {
				i = b.reference(i, j, e, q)
				continue
			}
			if b.is(k, "CREATE") {
				e.ddl = true
				b.ddl(k, j, e)
			}
			b.skip(i, k) // options and parameter types
			i, first = k, k
		case "INSERT", "UPDATE", "DELETE", "MERGE":
			if !start && (b.pg() || b.is(i-1, "THEN", "FOR", "ON") || b.is(i+1, "JOIN", "UNION")) ||
				!b.pg() && t.Key == "UPDATE" && b.is(i+1, "(") { // the trigger function
				i = b.reference(i, j, e, q)
				continue
			}
			if t.Key == "MERGE" {
				b.merge(i, j, e)
				return
			}
			q.verb, q.clause, q.insert = t.Key, "", t.Key == "INSERT"
			i = b.target(i+1, j, e, q, strings.ToLower(t.Key))
			if t.Key == "INSERT" && b.is(i, "(") && !b.is(i+1, "SELECT", "WITH", "(") {
				i = b.list(i, j)
			}
		case "TRUNCATE":
			if !start {
				i = b.reference(i, j, e, q)
				continue
			}
			if i++; b.is(i, "TABLE") {
				i++
			}
			for {
				i = b.target(i, j, e, q, "truncate")
				if !b.is(i, ",") || i >= j {
					break
				}
				i++
			}
		case "FROM":
			i++
			if q.verb == "RECEIVE" {
				i = b.target(i, j, e, q, "receive")
				continue
			}
			// EXTRACT(year FROM x), IS DISTINCT FROM and FOR SYSTEM_TIME FROM
			// name no table.
			if q.verb != "" && !(b.is(i-2, "DISTINCT") && b.is(i-3, "IS", "NOT")) && !b.is(i-2, "SYSTEM_TIME") {
				q.clause = "FROM"
				i = b.source(i, j, e, q)
			}
		case "USING":
			i++
			if q.verb == "DELETE" && q.clause != "FROM" {
				q.clause = "FROM"
				i = b.source(i, j, e, q)
			}
		case "JOIN", "APPLY":
			i++
			if q.clause == "FROM" {
				i = b.source(i, j, e, q)
			}
		case "INTO":
			i++
			if b.pg() {
				q.clause = "INTO"
			} else if q.verb == "RECEIVE" {
				i = b.target(i, j, e, q, "receive_into")
			} else if q.clause == "SELECT" || q.clause == "OUTPUT" {
				op := "select_into"
				if q.clause == "OUTPUT" {
					op = "output_into"
				}
				i = b.target(i, j, e, q, op)
				if op == "output_into" && b.is(i, "(") {
					i = b.list(i, j)
				}
			}
		case "WHERE", "GROUP", "HAVING", "ORDER", "VALUES", "RETURNING", "LIMIT", "OFFSET", "FETCH":
			q.clause = t.Key
			i++
		case "SET", "OUTPUT", "WINDOW":
			if b.is(i+1, "(") && b.pg() && q.verb != "UPDATE" && q.verb != "INSERT" {
				i = b.reference(i, j, e, q)
				continue
			}
			q.clause = t.Key
			i++
		case "OPTION":
			if i++; !b.pg() && b.is(i, "(") {
				i = b.list(i, j)
			}
		case "FOR":
			if !b.is(i+1, "SYSTEM_TIME") {
				q.clause = "FOR"
			}
			i++
		case "ON":
			if b.pg() && q.insert && b.is(i+1, "CONFLICT") {
				i = b.conflict(i, j, e)
				continue
			}
			i++
		case "CASE":
			i = b.caseExpression(i, j, e)
		case "AS":
			i++
			switch {
			case e.cast:
				i = b.typeName(i, j)
			case e.ddl:
			case i < j && !b.is(i, "(", "NOT", "MATERIALIZED"):
				if i++; b.is(i, "(") {
					i = b.list(i, j)
				}
			case i < j && b.is(i, "(") && q.clause == "FROM":
				i = b.list(i, j)
			}
		case "TABLE":
			i++
			// TABLE t is short for SELECT * FROM t. CREATE TABLE and the like are not.
			query := start || q.insert && q.clause == "" || b.is(i-2, "AS", "UNION", "ALL", "EXCEPT", "INTERSECT", "QUERY", "IN", "FOR")
			if b.pg() && query && i < j {
				q.verb = "SELECT"
				i = b.source(i, j, e, q)
			}
		case "NEXT":
			if b.is(i+1, "VALUE") && b.is(i+2, "FOR") && !b.pg() {
				name, n := b.name(i+3, j)
				b.access(Access{Mode: "sequence", Op: "next_value", Kind: "relation", Name: name}, i+3, n, e)
				i = max(n, i+3)
				continue
			}
			i = b.reference(i, j, e, q)
		case "EXEC", "EXECUTE":
			switch {
			case !b.pg():
				i = b.exec(i, j, e)
			case (start || b.is(i-1, "QUERY", "FOR", "IN")) && !b.is(i+1, "FUNCTION", "PROCEDURE"):
				b.dynamic(Dynamic{Kind: "execute", Constant: b.constant(i+1, j)}, i, i+1, e)
				i++
			default:
				i = b.reference(i, j, e, q)
			}
		default:
			i = b.reference(i, j, e, q)
		}
	}
	if q.target > 0 {
		a := &b.out.Accesses[q.target-1]
		if r, ok := q.aliases[b.fold(a.Name[0])]; ok {
			a.Name, a.Kind, a.Reason = r.Name, r.Kind, r.Reason
		}
	}
}

func (e env) inner() env {
	e.cast = false
	return e
}

func (b *builder) fold(name string) string {
	if b.pg() {
		return name
	}
	return strings.ToUpper(name)
}

// constant reports that the text at i, up to the next argument or clause,
// consists of string literals only.
func (b *builder) constant(i, j int) bool {
	any := false
	for ; i < j && !b.is(i, ",", "INTO", "USING", "LOOP", ";") && !(any && tsqlStarts[b.key(i)]); i++ {
		switch b.kind(i) {
		case sqlsyntax.TokenString, sqlsyntax.TokenNational, sqlsyntax.TokenDollar, sqlsyntax.TokenEscape:
			any = true
		default:
			if !b.is(i, "+", "||", "(", ")") {
				return false
			}
		}
	}
	return any
}

// literals reports that every argument from i is a literal and at least one is
// a string. Which argument holds the SQL depends on the routine and overload,
// so a single value known only at run time makes the whole call nonconstant.
func (b *builder) literals(i, j int) bool {
	any := false
	for ; i < j && !b.is(i, ";") && !(any && !b.pg() && tsqlStarts[b.key(i)]); i++ {
		switch b.kind(i) {
		case sqlsyntax.TokenString, sqlsyntax.TokenNational, sqlsyntax.TokenDollar, sqlsyntax.TokenEscape:
			any = true
		case sqlsyntax.TokenNumber:
		case sqlsyntax.TokenVariable:
			if !b.is(i+1, "=") { // a parameter name is not a value
				return false
			}
		default:
			if !b.is(i, "+", "||", "(", ")", ",", "=", "NULL", "TRUE", "FALSE") {
				return false
			}
		}
	}
	return any
}

// name reads a dotted name. T-SQL allows empty middle parts.
func (b *builder) name(i, j int) (parts []string, next int) {
	parts = []string{}
	for i < j {
		t := b.toks[i]
		switch t.Kind {
		case sqlsyntax.TokenWord:
			if b.pg() {
				parts = append(parts, strings.Map(func(r rune) rune {
					if r >= 'A' && r <= 'Z' {
						return r - 'A' + 'a'
					}
					return r
				}, t.Text))
			} else {
				parts = append(parts, t.Text)
			}
		case sqlsyntax.TokenQuoted, sqlsyntax.TokenVariable:
			parts = append(parts, t.Text)
		default:
			return parts, i
		}
		i++
		if i >= j || !b.is(i, ".") {
			return parts, i
		}
		i++
		for i < j && b.is(i, ".") {
			parts = append(parts, "")
			i++
		}
	}
	return parts, i
}

// typeName skips a type behind "::" or CAST(... AS. "double precision" and
// "timestamp with time zone" leave harmless words behind.
func (b *builder) typeName(i, j int) int {
	_, next := b.name(i, j)
	if next == i {
		return i
	}
	for next < j && b.is(next, "VARYING", "PRECISION") {
		next++
	}
	if next < j && b.is(next, "(") {
		next = b.list(next, j)
	}
	return next
}

// reference handles a name in an expression. Only calls are recorded.
func (b *builder) reference(i, j int, e env, q *query) int {
	t := b.toks[i]
	if t.Kind == sqlsyntax.TokenWord && b.reserved(t.Key) {
		return i + 1
	}
	parts, next := b.name(i, j)
	if next == i {
		return i + 1
	}
	if !b.pg() && next+1 < j && b.is(next, "::") {
		method, n := b.name(next+1, j)
		b.call(Call{Kind: "method", Name: append(parts, method...), Resolution: Unresolved, Reason: "clr_method"}, i, n, e)
		return n
	}
	if next >= j || !b.is(next, "(") {
		if len(parts) == 1 && (b.pg() && niladicPG[t.Key] || !b.pg() && niladicTSQL[t.Key]) {
			b.call(Call{Kind: "function", Name: parts, Resolution: Builtin}, i, next, e)
		}
		return next
	}
	if !b.callable(i, next, j, len(parts) == 1, e, q) {
		return next // the parenthesis is walked as an expression list
	}
	kind := "function"
	if b.pg() && b.is(i-1, "CALL") {
		kind = "procedure"
	}
	return b.invoke(i, next, j, parts, e, kind)
}

// callable rejects names whose parenthesis is known syntax.
func (b *builder) callable(i, open, j int, bare bool, e env, q *query) bool {
	t := b.toks[i]
	prev := b.key(i - 1)
	if t.Kind == sqlsyntax.TokenWord && bare {
		if sizedTypes[t.Key] && b.sized(i, open, j) {
			return false
		}
		switch t.Key {
		case "SETS":
			return prev != "GROUPING" && prev != "RESULT"
		case "ROLLUP", "CUBE":
			return q.clause != "GROUP"
		case "FILTER", "OVER", "WITHIN", "INCLUDE":
			return prev != ")"
		case "CONFLICT":
			return prev != "ON"
		}
	}
	if bare && (q.clause == "FOR" && !b.pg() || prev == "TABLESAMPLE") {
		return false // FOR XML PATH('row'), TABLESAMPLE SYSTEM (10)
	}
	if e.ddl {
		switch prev {
		case "TABLE", "ON", "INDEX", "REFERENCES", "CONSTRAINT", "VIEW", "FUNCTION", "PROCEDURE", "KEY", "UNIQUE", "EXISTS", "TRIGGER", "AGGREGATE":
			return false
		}
		return b.kind(i-1) == sqlsyntax.TokenSymbol || b.reserved(prev)
	}
	return true
}

// sized tells varchar(10) from CHAR(10), which is also a T-SQL function.
func (b *builder) sized(i, open, j int) bool {
	for k := open + 1; k < b.match[open] && k < j; k++ {
		if b.kind(k) != sqlsyntax.TokenNumber && !b.is(k, ",", "MAX", "-") {
			return false
		}
	}
	if b.pg() || !b.is(i, "CHAR", "NCHAR") {
		return true
	}
	return b.is(i-1, "AS") || b.is(i-1, "(") && b.is(i-2, "CONVERT", "TRY_CONVERT") ||
		b.kind(i-1) == sqlsyntax.TokenVariable || b.kind(i-1) == sqlsyntax.TokenQuoted ||
		b.kind(i-1) == sqlsyntax.TokenWord && !b.reserved(b.key(i-1)) && !notAlias[b.key(i-1)]
}

// invoke records the call at i whose arguments open at open.
func (b *builder) invoke(i, open, j int, parts []string, e env, kind string) int {
	next := b.group(open, j)
	b.seen[open] = true
	last := parts[len(parts)-1]
	key := strings.ToUpper(last)
	c := Call{Kind: kind, Name: parts}
	switch {
	case !b.pg() && len(parts) == 1 && remoteQueries[key]:
		b.dynamic(Dynamic{Kind: "remote_query", Name: parts, Constant: b.literals(open+1, b.match[open])}, i, next, e)
		return next
	case !b.pg() && len(parts) > 1 && slices.Contains([]string{"value", "query", "nodes", "exist", "modify"}, last):
		// XML methods are lower case only and take precedence over a schema.
		c.Kind, c.Resolution = "method", Builtin
	case !b.pg() && b.kind(i) == sqlsyntax.TokenVariable:
		c.Kind, c.Resolution, c.Reason = "method", Unresolved, "clr_method"
	case !b.pg() && len(parts) > 2:
		c.Resolution, c.Reason = Unresolved, "cross_database_or_method"
	case len(parts) > 1:
		c.Resolution = Qualified
	case b.kind(i) == sqlsyntax.TokenWord && keywordFunctions[key]:
		c.Resolution = Builtin
	case !b.pg() && kind == "function":
		c.Resolution = Builtin
	default:
		c.Resolution = Unqualified
	}
	if b.pg() && dynamicFunctions[key] {
		b.dynamic(Dynamic{Kind: "sql_argument_function", Name: parts, Constant: b.literals(open+1, b.match[open])}, i, next, e)
	}
	// A quoted name is never syntax: "cast"(x) calls a function. It can still
	// name one of the functions above.
	if b.kind(i) == sqlsyntax.TokenQuoted {
		key = ""
	}
	if len(parts) > 1 || key != "CAST" && key != "TREAT" {
		b.call(c, i, next, e)
	}
	e = e.inner()
	switch {
	case !b.pg() && len(parts) == 1 && key == "IIF":
		b.iif(i, open, e)
		return next
	case len(parts) == 1 && casts[key]:
		e.cast = true
	case !b.pg() && len(parts) == 1 && (key == "CONVERT" || key == "TRY_CONVERT"):
		b.level(b.typeName(open+1, b.match[open]), b.match[open], e, &query{})
		return next
	case !b.pg() && len(parts) == 1 && (key == "CONTAINSTABLE" || key == "FREETEXTTABLE" || key == "CHANGETABLE"):
		k := open + 1
		if b.is(k, "CHANGES", "VERSION") {
			k++
		}
		name, n := b.name(k, b.match[open])
		b.access(Access{Mode: "read", Op: strings.ToLower(key), Kind: "relation", Name: name}, k, n, e)
	}
	b.level(open+1, b.match[open], e, &query{})
	return next
}

func (b *builder) call(c Call, i, j int, e env) {
	c.At, c.arm = b.at(i, j), e.arm
	b.out.Calls = append(b.out.Calls, c)
}

func (b *builder) dynamic(d Dynamic, i, j int, e env) {
	d.At, d.arm = b.at(i, j), e.arm
	b.out.Dynamic = append(b.out.Dynamic, d)
}

func (b *builder) access(a Access, i, j int, e env) {
	a.At, a.arm = b.at(i, max(i, j)), e.arm
	if len(a.Name) == 0 {
		a.Name, a.Kind = []string{}, "unresolved"
		if a.Reason == "" {
			a.Reason = "no_name"
		}
	}
	b.out.Accesses = append(b.out.Accesses, a)
}

func (b *builder) relation(parts []string, i int, e env) string {
	switch {
	case b.kind(i) == sqlsyntax.TokenVariable:
		return "table_variable"
	case len(parts) == 1 && e.ctes.has(b.fold(parts[0])):
		return "cte"
	case b.pg():
		return "relation"
	case strings.HasPrefix(parts[len(parts)-1], "#"):
		return "temp_table"
	case len(parts) == 1 && b.out.Object.Kind == "trigger" && (strings.EqualFold(parts[0], "inserted") || strings.EqualFold(parts[0], "deleted")):
		return "transition_table"
	}
	return "relation"
}

// source reads one entry of a FROM clause with its alias.
func (b *builder) source(i, j int, e env, q *query) int {
	for i < j && b.is(i, "ONLY", "LATERAL") {
		i++
	}
	if i >= j {
		return i
	}
	entry := Access{Mode: "read", Op: "select"}
	switch {
	case b.is(i, "("):
		inner := i + 1
		for b.is(inner, "(") {
			inner++
		}
		sub := &query{}
		k := i + 1
		if !b.is(inner, "SELECT", "WITH", "VALUES", "TABLE", "INSERT", "UPDATE", "DELETE", "MERGE") {
			sub.verb, sub.clause = "SELECT", "FROM" // a parenthesized join
			if q.aliases == nil {
				q.aliases = map[string]Access{}
			}
			sub.aliases = q.aliases
			// The nested source opens the next parenthesis before level
			// can count this one.
			in := e.inner()
			if in.depth++; in.depth > maxDepth {
				b.problem("depth_limit", i, b.match[i])
				return b.group(i, j)
			}
			k = b.source(k, b.match[i], in, sub)
		}
		b.level(k, b.match[i], e.inner(), sub)
		i = b.group(i, j)
		entry.Kind, entry.Name, entry.Reason = "unresolved", []string{}, "derived_table"
	case b.is(i, "ROWS") && b.is(i+1, "FROM"):
		i += 2
		if b.is(i, "(") {
			b.level(i+1, b.match[i], e.inner(), &query{clause: "FROM"})
			i = b.group(i, j)
		}
	default:
		if b.toks[i].Kind == sqlsyntax.TokenWord && b.reserved(b.toks[i].Key) {
			return i
		}
		parts, next := b.name(i, j)
		if next == i {
			return i + 1
		}
		if next < j && b.is(next, "(") && !(!b.pg() && tableHints[b.key(next+1)] && len(parts) < 5) {
			i = b.invoke(i, next, j, parts, e, "table_function")
			for i < j && b.is(i, ".") { // OPENDATASOURCE(...).db.schema.table
				_, i = b.name(i+1, j)
			}
			if b.is(i, "WITH") && b.is(i+1, "(") {
				i = b.list(i+1, j) // OPENJSON schema
			}
			entry.Kind, entry.Name, entry.Reason = "unresolved", []string{}, "derived_table"
			break
		}
		entry.Kind, entry.Name = b.relation(parts, i, e), parts
		b.access(entry, i, next, e)
		i = next
		if b.is(i, "*") && b.pg() {
			i++
		}
	}
	if b.pg() && b.is(i, "WITH") && b.is(i+1, "ORDINALITY") {
		i += 2
	}
	return b.alias(i, j, e, q, entry)
}

func (b *builder) alias(i, j int, e env, q *query, entry Access) int {
	if b.is(i, "FOR") && b.is(i+1, "SYSTEM_TIME") {
		return i // the period expression follows, and hides the alias
	}
	if i < j && b.is(i, "AS") {
		i++
	}
	if i < j && (b.kind(i) == sqlsyntax.TokenQuoted || b.kind(i) == sqlsyntax.TokenWord && !b.reserved(b.key(i)) && !notAlias[b.key(i)]) {
		if q.aliases == nil {
			q.aliases = map[string]Access{}
		}
		name, _ := b.name(i, i+1)
		q.aliases[b.fold(name[0])] = entry
		i++
	}
	// Column aliases, PostgreSQL column definitions or a T-SQL table hint.
	for i < j && (b.is(i, "(") || b.is(i, "WITH") && b.is(i+1, "(")) {
		if b.is(i, "WITH") {
			i++
		}
		i = b.list(i, j)
	}
	return i
}

// target reads the table that a DML statement changes.
func (b *builder) target(i, j int, e env, q *query, op string) int {
	if b.is(i, "TOP") {
		if i++; b.is(i, "(") {
			b.level(i+1, b.match[i], e.inner(), &query{})
			i = b.group(i, j)
		} else {
			i++
		}
		if b.is(i, "PERCENT") {
			i++
		}
	}
	for i < j && b.is(i, "INTO", "FROM", "ONLY") {
		i++
	}
	a := Access{Mode: "write", Op: op}
	if b.pg() && b.is(i-1, "ONLY") && b.is(i, "(") { // ONLY (t) is ONLY t
		if parts, next := b.name(i+1, j); len(parts) > 0 && next == b.match[i] {
			a.Kind, a.Name = b.relation(parts, i+1, e), parts
			b.access(a, i+1, next, e)
			return b.group(i, j)
		}
	}
	if i >= j || b.is(i, "(") {
		a.Reason = "derived_table"
		b.access(a, i, i, e)
		return i
	}
	parts, next := b.name(i, j)
	if next < j && len(parts) == 1 && b.is(next, "(") && !b.pg() && remoteQueries[strings.ToUpper(parts[0])] {
		next = b.invoke(i, next, j, parts, e, "table_function")
		for next < j && b.is(next, ".") {
			_, next = b.name(next+1, j)
		}
		a.Reason = "remote_query"
		b.access(a, i, next, e)
		return next
	}
	if len(parts) > 0 {
		a.Kind, a.Name = b.relation(parts, i, e), parts
	}
	b.access(a, i, next, e)
	if !b.pg() && len(parts) == 1 && a.Kind == "relation" && (op == "update" || op == "delete") {
		q.target = len(b.out.Accesses)
	}
	return max(next, i)
}

// cteAt tells WITH cte AS (...) from hints and options.
func (b *builder) cteAt(i int) bool {
	if b.is(i+1, "XMLNAMESPACES") && !b.pg() {
		return true
	}
	if b.is(i+1, "RECURSIVE") && b.pg() {
		return true
	}
	return (b.kind(i+1) == sqlsyntax.TokenWord || b.kind(i+1) == sqlsyntax.TokenQuoted) && b.is(i+2, "AS", "(")
}

func (b *builder) with(i, j int, e *env) int {
	recursive := !b.pg()
	if b.pg() && b.is(i, "RECURSIVE") && !b.is(i+1, "AS") {
		recursive = true
		i++
	}
	if b.is(i, "XMLNAMESPACES") && b.is(i+1, "(") && !b.pg() {
		if i = b.list(i+1, j); !b.is(i, ",") {
			return i
		}
		i++
	}
	type cte struct {
		name string
		open int
	}
	var list []cte
	// Under RECURSIVE a body may name a later sibling, so find them all first.
	for more := true; more && i < j; {
		parts, next := b.name(i, i+1)
		if next == i {
			b.problem("unrecognized_cte", i, i+1)
			break
		}
		if i = next; b.is(i, "(") {
			i = b.list(i, j)
		}
		if b.is(i, "AS") {
			i++
		}
		for i < j && b.is(i, "NOT", "MATERIALIZED") {
			i++
		}
		if i >= j || !b.is(i, "(") {
			b.problem("unrecognized_cte", i, i+1)
			break
		}
		list = append(list, cte{b.fold(parts[0]), i})
		i = b.group(i, j)
		// PostgreSQL SEARCH and CYCLE clauses name columns only, and may
		// separate them with commas.
		for i < j && !b.is(i, "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "VALUES", "TABLE", "(", ";") &&
			!(b.is(i, ",") && b.is(i+2, "AS", "(")) {
			i++
		}
		if more = i < j && b.is(i, ","); more {
			i++
		}
	}
	outer := e.ctes
	for _, c := range list {
		e.ctes = &scope{c.name, e.ctes}
	}
	all := e.ctes
	visible := outer
	for _, c := range list {
		body := e.inner()
		switch own := (&scope{c.name, visible}); {
		case b.pg() && recursive:
			body.ctes = all
		case recursive:
			body.ctes = own
		default:
			body.ctes = visible
		}
		b.level(c.open+1, b.match[c.open], body, &query{})
		visible = &scope{c.name, visible}
	}
	return i
}

func (b *builder) caseExpression(i, j int, e env) int {
	end := b.match[i]
	var cuts []int // WHEN and ELSE of this CASE
	for k := i + 1; k < end; k++ {
		switch {
		case b.is(k, "(", "CASE") && b.match[k] > k:
			k = b.match[k]
		case b.is(k, "WHEN", "ELSE") && !b.is(k-1, "."):
			cuts = append(cuts, k)
		}
	}
	if end < 0 || len(cuts) == 0 || !b.is(cuts[0], "WHEN") {
		b.problem("unclosed_case", i, i+1)
		return i + 1
	}
	p := b.decide("case_expr", e.arm, i, i+1, cuts[0])
	p.end = end + 1
	e = e.inner()
	e.ddl = false
	b.level(i+1, cuts[0], e, &query{})
	hasElse := false
	for n, k := range cuts {
		next := end
		if n+1 < len(cuts) {
			next = cuts[n+1]
		}
		var a *arm
		body := k + 1
		if b.is(k, "ELSE") {
			hasElse = true
			a = b.add(p, "else", 0, 0)
		} else {
			then := b.find(k+1, next, "THEN")
			b.level(k+1, then, e, &query{})
			a = b.add(p, "when", k+1, then)
			body = then + 1
		}
		a.start, a.end = k, next
		inner := e
		inner.arm = a
		b.level(min(body, next), next, inner, &query{})
	}
	if !hasElse {
		b.addImplicit(p, "else")
	}
	return end + 1
}

// iif treats IIF as the CASE that SQL Server rewrites it to.
func (b *builder) iif(i, open int, e env) {
	end := b.match[open]
	yes := b.find(open+1, end, ",")
	no := b.find(min(yes+1, end), end, ",")
	p := b.decide("iif", e.arm, i, i, i)
	p.end = min(end+1, len(b.toks))
	b.level(open+1, yes, e, &query{})
	b.add(p, "then", open+1, yes)
	b.add(p, "else", 0, 0)
	for n, span := range [][2]int{{min(yes+1, end), no}, {min(no+1, end), end}} {
		a := p.arms[n]
		a.start, a.end = span[0], span[1]
		inner := e
		inner.arm = a
		b.level(span[0], span[1], inner, &query{})
	}
}

// merge treats each WHEN clause as a branch. A row that matches none of them
// takes the implicit one.
func (b *builder) merge(i, j int, e env) {
	q := &query{verb: "MERGE"}
	k := b.target(i+1, j, e, q, "merge")
	first := b.find(k, j, "WHEN")
	source := b.find(k, first, "USING")
	b.level(k, source, e, &query{})
	if source < first {
		q.clause = "FROM"
		b.level(b.source(source+1, first, e, q), first, e, q)
	}
	p := b.decide("merge", e.arm, i, i, first)
	tail := b.find(first, j, "OUTPUT", "OPTION", "RETURNING", ";")
	p.end = tail
	open := map[string]bool{"matched": true, "target": true, "source": true}
	for k = first; k < tail; {
		next := b.find(k+1, tail, "WHEN")
		then := b.find(k+1, next, "THEN")
		b.level(k+1, then, e, &query{})
		a := b.add(p, "when", k+1, then)
		a.start, a.end = k, next
		inner := e
		inner.arm = a
		// The action has no target of its own. It writes to the merge target.
		b.level(min(then+2, next), next, inner, &query{verb: "INSERT"})
		if b.find(k, then, "AND") == then {
			side := "target"
			if !b.is(k+1, "NOT") {
				side = "matched"
			} else if b.is(k+4, "SOURCE") {
				side = "source"
			}
			delete(open, side)
		}
		k = next
	}
	if len(open) > 0 {
		b.addImplicit(p, "none")
	}
	b.level(tail, j, e, &query{verb: "MERGE"})
}

// conflict treats ON CONFLICT as two branches of one INSERT.
func (b *builder) conflict(i, j int, e env) int {
	end := b.find(i, j, "RETURNING", ";")
	do := b.find(i, end, "DO")
	p := b.decide("on_conflict", e.arm, i, i, min(do+2, end))
	p.end = end
	b.addImplicit(p, "insert")
	a := b.add(p, "conflict", 0, 0)
	a.start, a.end = do, end
	b.level(i+2, do, e, &query{})
	e.arm = a
	b.level(min(do+2, end), end, e, &query{verb: "UPDATE"})
	return end
}

// exec handles the T-SQL EXECUTE statement up to j.
func (b *builder) exec(i, j int, e env) int {
	k := i + 1
	if b.is(k, "AS") {
		return j
	}
	if b.is(k, "(") {
		next := b.group(k, j)
		d := Dynamic{Kind: "exec_string", Constant: b.constant(k+1, b.match[k])}
		if b.is(next, "AT") {
			d.Kind = "exec_remote"
			if name, _ := b.name(next+1, j); len(name) > 0 {
				d.Name = name
			}
		}
		b.dynamic(d, i, next, e)
		b.level(k+1, b.match[k], e, &query{})
		return next
	}
	if b.kind(k) == sqlsyntax.TokenVariable && b.is(k+1, "=") {
		k += 2
	}
	parts, next := b.name(k, j)
	c := Call{Kind: "procedure", Name: parts, Resolution: Qualified}
	switch {
	case len(parts) == 0:
		b.problem("unrecognized_call", i, i+1)
		return i + 1
	case b.kind(k) == sqlsyntax.TokenVariable:
		c.Resolution, c.Reason = Unresolved, "variable_procedure"
	case len(parts) > 3:
		c.Resolution, c.Reason = Unresolved, "linked_server"
	case len(parts) == 1:
		c.Resolution = Unqualified
	}
	b.call(c, i, next, e)
	if last := parts[len(parts)-1]; dynamicProcedures[strings.ToUpper(last)] {
		constant := b.literals(next, j)
		if strings.EqualFold(last, "sp_executesql") {
			// The statement comes first unless the arguments are named.
			arg := next
			if b.is(arg+1, "=") && (strings.EqualFold(b.toks[arg].Text, "@stmt") || strings.EqualFold(b.toks[arg].Text, "@statement")) {
				arg += 2
			}
			constant = constant || b.constant(arg, j)
		}
		b.dynamic(Dynamic{Kind: "system_procedure", Name: parts, Constant: constant}, i, next, e)
	}
	return next
}
