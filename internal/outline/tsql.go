package outline

import (
	"strings"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// T-SQL has no mandatory statement terminator. A statement ends where a
// reserved word can only start the next one. All of these words are reserved,
// so they cannot be plain names. The continuations are listed in continues.
var tsqlStarts = set(`SELECT INSERT UPDATE DELETE MERGE WITH DECLARE SET IF WHILE BEGIN RETURN PRINT RAISERROR BREAK
	CONTINUE GOTO WAITFOR EXEC EXECUTE OPEN CLOSE FETCH DEALLOCATE COMMIT ROLLBACK SAVE TRUNCATE CREATE ALTER DROP
	GRANT REVOKE DENY USE BULK CHECKPOINT DBCC KILL RECONFIGURE REVERT BACKUP RESTORE SHUTDOWN READTEXT WRITETEXT
	UPDATETEXT SETUSER`)

// These cannot occur inside parentheses. Seeing one means a lost parenthesis.
var tsqlControl = set(`BEGIN WHILE DECLARE PRINT RETURN BREAK CONTINUE GOTO RAISERROR COMMIT ROLLBACK DEALLOCATE`)

// The first word decides the kind of every statement without inner statements.
var tsqlKinds = map[string]string{
	"INSERT": "insert", "UPDATE": "update", "DELETE": "delete", "MERGE": "merge", "PRINT": "print",
	"RETURN": "return", "RAISERROR": "raise", "THROW": "raise", "BREAK": "break", "CONTINUE": "continue", "GOTO": "goto",
	"WAITFOR": "waitfor", "EXEC": "exec", "EXECUTE": "exec", "OPEN": "cursor", "CLOSE": "cursor", "FETCH": "cursor",
	"DEALLOCATE": "cursor", "COMMIT": "transaction", "ROLLBACK": "transaction", "SAVE": "transaction", "BEGIN": "transaction",
	"TRUNCATE": "truncate", "CREATE": "ddl", "ALTER": "ddl", "DROP": "ddl", "ENABLE": "ddl", "DISABLE": "ddl",
	"GRANT": "permission", "REVOKE": "permission", "DENY": "permission", "REVERT": "security_context", "SETUSER": "security_context",
	"BULK": "bulk_insert", "SEND": "service_broker", "RECEIVE": "service_broker", "MOVE": "service_broker", "GET": "service_broker",
	"END": "service_broker", "USE": "other", "CHECKPOINT": "other", "DBCC": "other", "KILL": "other", "RECONFIGURE": "other",
	"BACKUP": "other", "RESTORE": "other", "SHUTDOWN": "other", "READTEXT": "text_pointer", "WRITETEXT": "text_pointer", "UPDATETEXT": "text_pointer",
}

func (b *builder) tsql() {
	o, n := &b.out.Object, len(b.toks)
	i := 0
	switch {
	case b.is(0, "CREATE") && b.is(1, "OR") && b.is(2, "ALTER"):
		i = 3
	case b.is(0, "CREATE", "ALTER"):
		i = 1
	}
	kind := b.key(i)
	if i == 0 || !b.is(i, "PROC", "PROCEDURE", "FUNCTION", "TRIGGER") {
		b.region("object_kind", 0, n, nil)
		return
	}
	o.Language = "tsql"
	o.Name, i = b.name(i+1, n)
	switch kind {
	case "PROC", "PROCEDURE":
		o.Kind = "procedure"
		i = b.bodyAs(i)
	case "TRIGGER":
		o.Kind = "trigger"
		i = b.trigger(i)
	case "FUNCTION":
		o.Kind = "scalar_function"
		if i = b.find(i, n, "RETURNS"); b.is(i+1, "TABLE") {
			o.Kind = "inline_table_function"
		} else if b.kind(i+1) == sqlsyntax.TokenVariable {
			o.Kind = "table_function"
		}
		begin := b.find(i, n, "BEGIN", "RETURN", "EXTERNAL")
		if o.Kind == "table_function" && begin < n {
			b.analyze(i+1, b.find(i+1, begin, "WITH", "AS"), env{ddl: true}, "")
		}
		i = begin
	}
	switch {
	case i >= n:
		b.region("missing_body", 0, n, nil)
		return
	case b.is(i, "EXTERNAL"):
		o.Language = "external"
		b.region("external_body", i, n, nil)
		return
	case o.Kind == "inline_table_function" && b.is(i, "RETURN"):
		end := n
		for end > i+1 && b.is(end-1, ";") {
			end--
		}
		b.statement("return", -1, nil, i, end)
		b.body = i
		b.analyze(i+1, end, env{}, "")
		return
	}
	b.pos, b.end, b.body = i, n, i
	for b.pos < b.end {
		b.tsqlList(nil, -1, 0)
		if b.pos < b.end { // an END or ELSE that nothing opened
			b.problem("unexpected_"+strings.ToLower(b.key(b.pos)), b.pos, b.pos+1)
			if b.pos++; b.is(b.pos, "TRY", "CATCH") {
				b.pos++
			}
		}
	}
}

// bodyAs finds the AS that starts the body. "@p AS int" and "EXECUTE AS" are
// also legal in a header.
func (b *builder) bodyAs(i int) int {
	n := len(b.toks)
	for i = b.find(i, n, "AS"); i < n; i = b.find(i+1, n, "AS") {
		if b.kind(i-1) != sqlsyntax.TokenVariable && !b.is(i-1, "EXECUTE", "EXEC") {
			return i + 1
		}
	}
	return n
}

func (b *builder) trigger(i int) int {
	o := &b.out.Object
	body := b.bodyAs(i)
	timing := b.find(i, body, "FOR", "AFTER", "INSTEAD")
	if b.is(i, "ON") {
		if name, _ := b.name(i+1, timing); len(name) > 0 {
			o.On = name
		}
	}
	if o.Timing = "after"; b.is(timing, "INSTEAD") {
		o.Timing = "instead_of"
		timing++
	}
	for k := timing + 1; k < body && b.kind(k) == sqlsyntax.TokenWord; k += 2 {
		if o.Events = append(o.Events, strings.ToLower(b.toks[k].Text)); !b.is(k+1, ",") {
			break
		}
	}
	return body
}

// region reports text that could not be parsed, and still looks for dynamic
// SQL, calls and tables in it. These lists are then incomplete.
func (b *builder) region(reason string, i, j int, a *arm) {
	b.problem(reason, i, j)
	b.analyze(i, j, env{arm: a}, "")
}

// tsqlList parses statements up to an END or ELSE that it does not own.
func (b *builder) tsqlList(a *arm, parent, depth int) {
	for b.pos < b.end {
		switch {
		case b.is(b.pos, ";"):
			b.pos++
		case b.is(b.pos, "ELSE"), b.is(b.pos, "END") && !b.is(b.pos+1, "CONVERSATION"):
			return
		default:
			b.tsqlStatement(a, parent, depth)
		}
	}
}

// tooDeep gives up on the rest of the definition.
func (b *builder) tooDeep(a *arm, depth int) bool {
	if depth <= maxDepth {
		return false
	}
	b.region("depth_limit", b.pos, b.end, a)
	b.pos = b.end
	return true
}

func (b *builder) tsqlStatement(a *arm, parent, depth int) {
	if b.tooDeep(a, depth) {
		return
	}
	i := b.pos
	switch key := b.key(i); {
	case b.kind(i) == sqlsyntax.TokenWord && b.is(i+1, ":") && !tsqlStarts[key]:
		b.statement("label", parent, a, i, i+2)
		b.pos += 2
	case key == "IF":
		b.tsqlIf(a, parent, depth)
	case key == "WHILE":
		p := b.decide("loop", a, i, i, i)
		s := b.statement("while", parent, a, i, i)
		b.pos = b.tsqlEnd(i, "IF")
		b.analyze(i+1, b.pos, env{arm: a}, "")
		body := b.add(p, "body", i+1, b.pos)
		b.tsqlInner(body, s, depth)
		body.start, body.end, p.end = i, b.pos, b.pos
		b.addImplicit(p, "zero")
		b.close(s, b.pos)
	case key == "BEGIN" && b.is(i+1, "TRY"):
		b.tsqlTry(a, parent, depth)
	case key == "BEGIN" && !b.is(i+1, "TRAN", "TRANSACTION", "DISTRIBUTED", "DIALOG", "CONVERSATION"):
		s := b.statement("block", parent, a, i, i)
		if b.pos++; b.is(b.pos, "CATCH") {
			b.problem("unexpected_catch", i, i+2)
			b.pos++
		} else if b.is(b.pos, "ATOMIC") && b.is(b.pos+1, "WITH") && b.is(b.pos+2, "(") {
			b.pair(b.pos+2, b.end)
			b.pos = b.list(b.pos+2, b.end)
		}
		b.tsqlList(a, s, depth+1)
		b.tsqlClose(i, "")
		b.close(s, b.pos)
	default:
		b.tsqlSimple(a, parent)
	}
}

// tsqlInner parses the single statement that IF, ELSE and WHILE require.
func (b *builder) tsqlInner(a *arm, parent, depth int) {
	if b.pos >= b.end || b.is(b.pos, ";", "ELSE", "END") && !b.is(b.pos+1, "CONVERSATION") {
		b.problem("missing_statement", b.pos, b.pos+1)
		return
	}
	b.tsqlStatement(a, parent, depth+1)
}

// tsqlClose consumes END [TRY|CATCH] of the block opened at i.
func (b *builder) tsqlClose(i int, word string) bool {
	if !b.is(b.pos, "END") || b.pos >= b.end || word != "" && !b.is(b.pos+1, word) ||
		word == "" && b.is(b.pos+1, "TRY", "CATCH") {
		b.problem("unclosed_block", i, i+1)
		return false
	}
	if b.pos++; word != "" {
		b.pos++
	}
	return true
}

// tsqlIf flattens ELSE IF chains, like ELSIF in PL/pgSQL.
func (b *builder) tsqlIf(a *arm, parent, depth int) {
	start := b.pos
	p := b.decide("if", a, start, start, start)
	s := b.statement("if", parent, a, start, start)
	role, from := "then", start
	for {
		cond := b.pos + 1
		b.pos = b.tsqlEnd(b.pos, "IF")
		b.analyze(cond, b.pos, env{arm: a}, "")
		then := b.add(p, role, cond, b.pos)
		b.tsqlInner(then, s, depth)
		then.start, then.end = from, b.pos
		next := b.pos
		for b.is(next, ";") {
			next++
		}
		if next >= b.end || !b.is(next, "ELSE") {
			b.addImplicit(p, "else")
			break
		}
		b.pos, from = next+1, next
		if !b.is(b.pos, "IF") {
			other := b.add(p, "else", 0, 0)
			b.tsqlInner(other, s, depth)
			other.start, other.end = from, b.pos
			break
		}
		role = "elsif"
	}
	p.end = b.pos
	b.close(s, b.pos)
}

func (b *builder) tsqlTry(a *arm, parent, depth int) {
	start := b.pos
	p := b.decide("try", a, start, start, start)
	s := b.statement("try", parent, a, start, start)
	body := b.add(p, "body", 0, 0)
	b.pos += 2
	b.tsqlList(body, s, depth+1)
	closed := b.tsqlClose(start, "TRY")
	body.start, body.end = start, b.pos
	for closed && b.is(b.pos, ";") {
		b.pos++
	}
	if closed && b.is(b.pos, "BEGIN") && b.is(b.pos+1, "CATCH") {
		from := b.pos
		handler := b.add(p, "catch", 0, 0)
		b.pos += 2
		b.tsqlList(handler, s, depth+1)
		b.tsqlClose(from, "CATCH")
		handler.start, handler.end = from, b.pos
	} else if closed {
		b.problem("missing_catch", start, start+2)
	}
	p.end = b.pos
	b.close(s, b.pos)
}

func (b *builder) tsqlSimple(a *arm, parent int) {
	i := b.pos
	key := b.key(i)
	kind := tsqlKinds[key]
	verb := key
	e := env{arm: a}
	switch {
	case key == "SELECT" || key == "WITH":
		main := i
		if key == "WITH" {
			main = b.find(i, b.end, "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE")
		}
		if kind = tsqlKinds[b.key(main)]; kind == "" {
			kind = "select"
		}
	case key == "DECLARE":
		kind = "declare"
		e.ddl = true
		if b.kind(i+1) != sqlsyntax.TokenVariable {
			kind, e.ddl = "declare_cursor", false
		}
	case key == "SET":
		if kind = "set_option"; b.kind(i+1) == sqlsyntax.TokenVariable {
			kind = "assign"
		}
	case (key == "EXEC" || key == "EXECUTE") && b.is(i+1, "AS"):
		kind = "security_context"
	case key == "BEGIN" && b.is(i+1, "DIALOG", "CONVERSATION"):
		kind = "service_broker"
	case (key == "ENABLE" || key == "DISABLE") && !b.is(i+1, "TRIGGER"),
		key == "SEND" && !b.is(i+1, "ON"), (key == "MOVE" || key == "GET") && !b.is(i+1, "CONVERSATION"):
		kind = ""
	}
	b.pos = b.tsqlEnd(i, verb)
	if kind == "" {
		b.statement("unknown", parent, a, i, b.pos)
		b.region("unrecognized_statement", i, b.pos, a)
		return
	}
	s := b.statement(kind, parent, a, i, b.pos)
	switch kind {
	case "select":
		// Distinguish result sets from assignments and new tables.
		from := b.find(i, b.pos, "FROM", "UNION", "WHERE", "FOR")
		if b.find(i, from, "INTO") < from {
			b.out.Statements[s].Kind = "select_into"
		} else if k := b.selectItem(b.find(i, b.pos, "SELECT")+1, b.pos); b.kind(k) == sqlsyntax.TokenVariable && b.assigns(k+1) {
			b.out.Statements[s].Kind = "select_assign"
		}
	case "text_pointer":
		b.skip(i, b.pos)
		k := i + 1
		if b.is(k, "BULK") {
			k++
		}
		// The last part is the column.
		mode := "write"
		if key == "READTEXT" {
			mode = "read"
		}
		if name, next := b.name(k, b.pos); len(name) > 1 {
			name = name[:len(name)-1]
			b.access(Access{Mode: mode, Op: strings.ToLower(key), Kind: b.relation(name, k, e), Name: name}, k, next, e)
		} else {
			b.problem("unrecognized_statement", i, b.pos)
		}
		return
	case "permission", "security_context", "other", "goto", "break", "continue", "transaction", "set_option", "cursor":
		b.skip(i, b.pos)
		return
	case "service_broker":
		if key != "RECEIVE" && key != "GET" {
			// Names here may be followed by the message in parentheses.
			b.pair(i, b.pos)
			for k := i; k < b.pos; k++ {
				if b.is(k, "(") {
					b.level(k+1, b.match[k], e, &query{})
					k = b.match[k]
				}
			}
			return
		}
	case "ddl":
		e.ddl = true
		b.ddl(i, b.pos, e)
	case "bulk_insert":
		b.pair(i, b.pos)
		b.target(i+2, b.pos, e, &query{}, "bulk_insert")
		b.skip(i, b.pos)
		return
	case "update":
		if b.is(i+1, "STATISTICS") {
			b.out.Statements[s].Kind = "other"
			b.skip(i, b.pos)
			return
		}
	}
	b.analyze(i, b.pos, e, "")
}

func (b *builder) selectItem(i, j int) int {
	for i < j && b.is(i, "ALL", "DISTINCT", "TOP", "PERCENT", "WITH", "TIES") {
		if b.is(i, "TOP") {
			if i++; b.is(i, "(") {
				for depth := 0; i < j; i++ {
					if b.is(i, "(") {
						depth++
					} else if b.is(i, ")") {
						if depth--; depth == 0 {
							break
						}
					}
				}
			}
		}
		i++
	}
	return i
}

// assigns reports "=" and the compound operators, which are two tokens.
func (b *builder) assigns(i int) bool {
	return b.is(i, "=") || b.is(i, "+", "-", "*", "/", "%", "&", "|", "^") && b.is(i+1, "=")
}

// ddl records the tables of CREATE, ALTER and DROP TABLE.
func (b *builder) ddl(i, j int, e env) {
	op := strings.ToLower(b.key(i))
	k := i + 1
	for b.is(k, "TEMP", "TEMPORARY", "UNLOGGED", "GLOBAL", "LOCAL", "EXTERNAL", "FOREIGN") {
		k++
	}
	if b.is(i, "REFRESH") && b.is(k, "MATERIALIZED") && b.is(k+1, "VIEW") {
		if k += 2; b.is(k, "CONCURRENTLY") {
			k++
		}
		name, next := b.name(k, j)
		if len(name) > 0 {
			b.access(Access{Mode: "ddl", Op: op, Kind: b.relation(name, k, e), Name: name}, k, next, e)
		}
		return
	}
	if !b.is(k, "TABLE") {
		return
	}
	for k++; b.is(k, "IF", "NOT", "EXISTS", "ONLY"); k++ {
	}
	for k < j {
		parts, next := b.name(k, j)
		if next == k {
			return
		}
		b.access(Access{Mode: "ddl", Op: op, Kind: b.relation(parts, k, e), Name: parts}, k, next, e)
		if k = next + 1; op != "drop" || !b.is(next, ",") {
			// ALTER TABLE ... SWITCH moves the rows of a partition.
			if s := b.find(next, j, "SWITCH"); op == "alter" && s < j {
				if to := b.find(s, j, "TO") + 1; to < j {
					name, end := b.name(to, j)
					if len(name) > 0 {
						b.access(Access{Mode: "ddl", Op: "switch", Kind: b.relation(name, to, e), Name: name}, to, end, e)
					}
				}
			}
			return
		}
	}
}

// tsqlEnd returns the end of the statement or condition that starts at i.
// verb is its first word, or IF for the condition of IF and WHILE.
func (b *builder) tsqlEnd(i int, verb string) int {
	var (
		depth, cases int
		open         = -1
		withMain     = verb == "WITH"                  // a CTE awaits its main statement
		withSource   = verb == "INSERT"                // INSERT awaits SELECT or EXEC
		withSet      = verb == "UPDATE"                // UPDATE awaits SET
		permissions  = tsqlKinds[verb] == "permission" // until ON, TO or FROM
		ddl          = tsqlKinds[verb] == "ddl"        //
		conditional  = verb == "IF" || verb == "WHILE" //
	)
	if verb == "ALTER" && b.is(i+1, "DATABASE") {
		withSet = true
	}
	for k := i + 1; k < b.end; k++ {
		key := b.key(k)
		if b.is(k-1, ".") && b.kind(k) == sqlsyntax.TokenWord {
			continue
		}
		if depth > 0 {
			switch {
			case key == "(":
				depth++
			case key == ")":
				depth--
			case key == ";" || tsqlControl[key]:
				b.problem("unbalanced_parenthesis", open, open+1)
				return k
			}
			continue
		}
		switch key {
		case "":
			continue
		case "(":
			depth++
			open = k
			continue
		case ";":
			if verb == "EXEC" || verb == "EXECUTE" {
				if b.kind(k+1) == sqlsyntax.TokenNumber {
					continue // EXEC dbo.p;2 selects a numbered procedure
				}
			}
			return k
		case ":":
			if b.kind(k-1) == sqlsyntax.TokenWord && !b.reserved(b.key(k-1)) && k-1 > i {
				return k - 1 // the alias-like word before it was a label
			}
			continue
		case "CASE":
			cases++
			continue
		case "END":
			if cases > 0 {
				cases--
				continue
			}
			return k
		case "ELSE":
			if cases > 0 {
				continue
			}
			return k
		case "ON", "TO", "FROM":
			permissions = false
			continue
		case "VALUES":
			withSource = false
			continue
		}
		if conditional && cases == 0 && b.tsqlSoftStart(k) {
			return k
		}
		if !tsqlStarts[key] {
			continue
		}
		prev := b.key(k - 1)
		switch {
		case permissions:
			continue
		case key == "UPDATE" && b.is(k+1, "("):
			continue // the trigger function UPDATE(column)
		case key == "BULK" && (prev == "WRITETEXT" || prev == "UPDATETEXT"):
			continue
		case key == "WITH" && !b.cteAt(k):
			continue
		case key == "WITH" && prev == "FOR":
			withMain = true
			continue
		case key == "GRANT" && (prev == "WITH" || prev == "REVOKE"):
			continue
		case key == "IF" && ddl && b.is(k+1, "EXISTS", "NOT"):
			continue
		case key == "FETCH" && (prev == "ROW" || prev == "ROWS") && b.is(k+1, "NEXT", "FIRST") && !b.is(k+2, "FROM"):
			continue
		case key == "SELECT" && (prev == "UNION" || prev == "ALL" || prev == "EXCEPT" || prev == "INTERSECT" || prev == "FOR"):
			continue
		case key == "INSERT" && verb == "BULK":
			continue
		case withMain && (key == "SELECT" || key == "INSERT" || key == "UPDATE" || key == "DELETE" || key == "MERGE"):
			withMain, withSource, withSet = false, key == "INSERT", key == "UPDATE"
			continue
		case withSource && (key == "SELECT" || key == "EXEC" || key == "EXECUTE"):
			withSource = false
			continue
		case prev == "THEN" && cases == 0 && (key == "UPDATE" || key == "DELETE" || key == "INSERT"):
			withSet = key == "UPDATE"
			continue
		case key == "SET" && (withSet || ddl && (b.is(k+1, "(") || prev == "DELETE" || prev == "UPDATE")):
			withSet = false
			continue
		case (key == "UPDATE" || key == "DELETE") && (prev == "ON" || prev == "FOR"):
			continue
		case (key == "EXECUTE" || key == "EXEC") && prev == "WITH":
			continue
		case verb == "ALTER" && (key == "ALTER" && b.is(k+1, "COLUMN") || key == "DROP" && b.is(k+1, "COLUMN", "CONSTRAINT", "PERIOD")):
			continue
		}
		if cases > 0 {
			b.problem("unclosed_case", i, i+1)
		}
		return k
	}
	if depth > 0 {
		b.problem("unbalanced_parenthesis", open, open+1)
	}
	return b.end
}

// tsqlSoftStart finds the statements that start with a word which is not
// reserved. They only matter directly behind a condition. Elsewhere SQL Server
// requires a semicolon before them.
func (b *builder) tsqlSoftStart(k int) bool {
	if b.kind(k-1) == sqlsyntax.TokenSymbol && !b.is(k-1, ")") || b.reserved(b.key(k-1)) && !b.is(k-1, "NULL") || b.is(k-1, "IF", "WHILE") {
		return false
	}
	switch b.key(k) {
	case "THROW":
		return true
	case "SEND":
		return b.is(k+1, "ON")
	case "RECEIVE":
		return true
	case "MOVE", "GET":
		return b.is(k+1, "CONVERSATION")
	case "ENABLE", "DISABLE":
		return b.is(k+1, "TRIGGER")
	}
	return false
}
