package outline

import (
	"strings"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

var sqlKinds = map[string]string{
	"SELECT": "select", "VALUES": "select", "TABLE": "select", "INSERT": "insert", "UPDATE": "update", "DELETE": "delete",
	"MERGE": "merge", "TRUNCATE": "truncate", "COPY": "copy", "CREATE": "ddl", "ALTER": "ddl", "DROP": "ddl", "REFRESH": "ddl",
	"REINDEX": "ddl", "CLUSTER": "ddl", "COMMENT": "ddl", "SECURITY": "ddl", "IMPORT": "ddl", "GRANT": "permission", "REVOKE": "permission",
	"REASSIGN": "permission", "SET": "set_option", "RESET": "set_option", "SHOW": "set_option", "DISCARD": "set_option",
	"ANALYZE": "other", "ANALYSE": "other", "VACUUM": "other", "LOCK": "other", "NOTIFY": "other", "LISTEN": "other",
	"UNLISTEN": "other", "EXPLAIN": "other", "CHECKPOINT": "other", "LOAD": "other", "PREPARE": "other", "DEALLOCATE": "other",
	"DECLARE": "declare_cursor", "EXECUTE": "execute", "CALL": "call", "DO": "do",
}

// Statements of PL/pgSQL itself, apart from control structures.
var plKinds = map[string]string{
	"RETURN": "return", "RAISE": "raise", "ASSERT": "assert", "EXECUTE": "execute", "PERFORM": "perform", "GET": "get_diagnostics",
	"OPEN": "cursor", "FETCH": "cursor", "MOVE": "cursor", "CLOSE": "cursor", "COMMIT": "transaction", "ROLLBACK": "transaction",
	"NULL": "null", "EXIT": "exit", "CONTINUE": "continue",
}

func (b *builder) postgres() {
	o, n := &b.out.Object, len(b.toks)
	i := 1
	if b.is(1, "OR") && b.is(2, "REPLACE") {
		i = 3
	}
	if !b.is(0, "CREATE") || !b.is(i, "FUNCTION", "PROCEDURE") {
		b.region("object_kind", 0, n, nil)
		return
	}
	o.Kind = "scalar_function"
	if b.is(i, "PROCEDURE") {
		o.Kind = "procedure"
	}
	o.Name, i = b.name(i+1, n)
	b.pair(0, n)
	if b.is(i, "(") {
		b.defaults(i+1, b.match[i])
		i = b.group(i, n)
	}
	body, language, atomic := -1, -1, -1
	for ; i < n && atomic < 0; i++ {
		switch {
		case b.is(i, "("):
			i = b.group(i, n) - 1
		case b.is(i, "RETURNS") && b.is(i+1, "TRIGGER", "EVENT_TRIGGER"):
			o.Kind = "trigger_function"
		case b.is(i, "RETURNS") && b.is(i+1, "TABLE", "SETOF"):
			o.Kind = "table_function"
		case b.is(i, "LANGUAGE"):
			language = i + 1
			i++
		case b.is(i, "AS") && body < 0:
			body = i + 1
			i++
		case b.is(i, "BEGIN", "RETURN"):
			atomic = i
		}
	}
	if o.Language = "sql"; language > 0 && language < n {
		o.Language = strings.ToLower(b.toks[language].Text)
	}
	switch {
	case o.Language != "sql" && o.Language != "plpgsql":
		b.region("unsupported_language", language, language+1, nil)
	case atomic >= 0:
		b.pos, b.end, b.body = atomic, n, atomic
		b.sqlBody()
	case body < 0 || body >= n:
		b.problem("missing_body", 0, n)
	case !b.embed(body):
		b.problem("unsupported_body_quoting", body, body+1)
	case o.Language == "sql":
		b.sqlBody()
	default:
		b.plpgsql()
	}
}

// defaults looks for calls in the default values of parameters.
func (b *builder) defaults(i, j int) {
	for i < j {
		next := b.find(i, j, ",")
		if k := b.find(i, next, "DEFAULT", "=", ":="); k < next {
			b.level(k+1, next, env{}, &query{verb: "SELECT"})
		}
		i = next + 1
	}
}

// embed appends the tokens of a quoted body with offsets into the definition.
func (b *builder) embed(i int) bool {
	t := b.toks[i]
	raw := b.src.SQL[t.Start:t.End]
	var at func(int) int
	switch t.Kind {
	case sqlsyntax.TokenDollar:
		start := t.Start + (len(raw)-len(t.Text))/2
		at = func(n int) int { return start + n }
	case sqlsyntax.TokenString:
		// Each doubled quote shifts the rest by one byte. The closing quote
		// gives the offset after the last byte.
		offsets := make([]int, 0, len(t.Text)+1)
		for k := 1; k < len(raw); k++ {
			offsets = append(offsets, t.Start+k)
			if raw[k] == '\'' {
				k++
			}
		}
		at = func(n int) int { return offsets[n] }
	default:
		return false
	}
	b.pos, b.body = len(b.toks), len(b.toks)
	for _, t := range b.lex(t.Text) {
		t.Start, t.End = at(t.Start), at(t.End)
		b.toks = append(b.toks, t)
	}
	b.end = len(b.toks)
	b.match = nil
	return true
}

// semicolon returns the end of the statement at i. CREATE FUNCTION may hold
// statements of its own between BEGIN ATOMIC and END.
func (b *builder) semicolon(i int) int {
	nested, k := 0, i+1
	if b.is(k, "OR") {
		k += 2
	}
	routine := b.is(i, "CREATE") && b.is(k, "FUNCTION", "PROCEDURE")
	for k = i; k < b.end; k++ {
		switch {
		case b.is(k, ";") && nested == 0:
			return k
		case !routine || b.is(k-1, "."):
		case b.is(k, "CASE", "BEGIN"):
			nested++
		case b.is(k, "END"):
			nested = max(0, nested-1)
		}
	}
	return b.end
}

func (b *builder) sqlBody() {
	s, atomic := -1, b.is(b.pos, "BEGIN")
	start := b.pos
	if atomic {
		s = b.statement("block", -1, nil, start, b.end)
		if b.pos++; b.is(b.pos, "ATOMIC") {
			b.pos++
		}
	}
	for b.pos < b.end {
		i := b.pos
		if b.is(i, ";") {
			b.pos++
			continue
		}
		if atomic && b.is(i, "END") {
			atomic = false
			b.pos++
			b.close(s, b.pos)
			continue
		}
		b.pos = b.semicolon(i)
		if b.is(i, "RETURN") {
			b.statement("return", s, nil, i, b.pos)
			b.analyze(i+1, b.pos, env{}, "SELECT")
			continue
		}
		b.sqlStatement(nil, s, i, b.pos)
	}
	if atomic {
		b.problem("unclosed_block", start, start+1)
	}
}

// wrapped returns the start of the command inside EXPLAIN or PREPARE, or i.
// EXPLAIN ANALYZE runs it. Plain EXPLAIN does not, but an extra entry can be
// dismissed and a missing one cannot. Both words are also valid names.
func (b *builder) wrapped(i, j int) int {
	k := i + 1
	if b.is(i, "PREPARE") {
		if _, k = b.name(k, j); b.is(k, "(") {
			k = b.group(k, j)
		}
		if !b.is(k, "AS") {
			return i
		}
		k++
	} else if b.is(k, "(") {
		k = b.group(k, j)
	} else {
		for b.is(k, "ANALYZE", "ANALYSE", "VERBOSE") {
			k++
		}
	}
	if k < j && (b.is(k, "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "VALUES", "TABLE", "WITH", "EXECUTE", "DECLARE", "CREATE", "REFRESH") ||
		b.is(k, "(") && k > i+1) {
		return k
	}
	return i
}

// sqlStatement records one SQL command in [i, j).
func (b *builder) sqlStatement(a *arm, parent, i, j int) {
	e := env{arm: a}
	main := i
	for b.is(main, "(") {
		main++
	}
	if b.is(main, "WITH") {
		with := main
		main = b.find(with, j, "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "VALUES", "TABLE")
		// A CTE body follows AS. Any other query in parentheses is the main one.
		for k, open := with, 0; main == j && k < j; k++ {
			switch {
			case b.is(k, ")"):
				open--
			case b.is(k, "("):
				if open == 0 && !b.is(k-1, "AS", "MATERIALIZED") {
					q := k + 1
					for b.is(q, "(") {
						q++
					}
					if b.is(q, "SELECT", "VALUES", "TABLE", "WITH") {
						main = k
					}
				}
				open++
			}
		}
		for b.is(main, "(") {
			main++
		}
	}
	kind := sqlKinds[b.key(main)]
	if kind == "" {
		b.statement("unknown", parent, a, i, j)
		b.region("unrecognized_statement", i, j, a)
		return
	}
	b.statement(kind, parent, a, i, j)
	switch kind {
	case "permission", "set_option":
		b.skip(i, j)
		return
	case "ddl":
		e.ddl = true
		b.ddl(i, j, e)
	case "do":
		b.dynamic(Dynamic{Kind: "do_block", Constant: true}, i, j, e)
		b.skip(i, j)
		return
	case "copy":
		b.pair(i, j)
		if k := b.find(i+1, j, "PROGRAM"); k < j && b.is(k-1, "FROM", "TO") {
			b.dynamic(Dynamic{Kind: "copy_program", Constant: true}, k, j, e) // the grammar allows only a literal
		}
		if b.is(i+1, "(") {
			break
		}
		name, next := b.name(i+1, j)
		mode := "read"
		if b.find(next, j, "FROM") < j {
			mode = "write"
		}
		b.access(Access{Mode: mode, Op: "copy", Kind: b.relation(name, i+1, e), Name: name}, i+1, next, e)
		where := b.find(next, j, "WHERE")
		b.skip(next, where)
		b.level(where, j, e, &query{})
		return
	}
	b.analyze(i, j, e, "")
}

func (b *builder) plpgsql() {
	// "#variable_conflict use_column" and similar compiler options.
	for b.is(b.pos, "#") {
		b.pos = min(b.pos+3, b.end)
	}
	for first := true; b.pos < b.end; first = false {
		i := b.pos
		switch {
		case b.is(i, ";"):
			b.pos++
		case first:
			b.plStatement(nil, -1, 0)
			if s := b.out.Statements; len(s) == 0 || s[0].Kind != "block" {
				b.problem("expected_begin", i, i+1)
			}
		case b.is(i, "END", "ELSE", "ELSIF", "ELSEIF", "WHEN", "EXCEPTION"):
			b.pos = min(b.semicolon(i)+1, b.end)
			b.region("unexpected_"+strings.ToLower(b.key(i)), i, b.pos, nil)
		default:
			b.problem("trailing_text", i, i+1)
			b.plStatement(nil, -1, 0)
		}
	}
}

// plList parses statements up to a word that belongs to the caller.
func (b *builder) plList(a *arm, parent, depth int) {
	for b.pos < b.end {
		switch {
		case b.is(b.pos, ";"):
			b.pos++
		case b.is(b.pos, "END", "EXCEPTION", "ELSE", "ELSIF", "ELSEIF", "WHEN") && !b.plAssigns(b.pos):
			return
		default:
			b.plStatement(a, parent, depth)
		}
	}
}

// plAssigns recognizes "target := value", even if target is a keyword such as
// open. Targets may have fields and subscripts.
func (b *builder) plAssigns(i int) bool {
	switch b.kind(i) {
	case sqlsyntax.TokenWord, sqlsyntax.TokenQuoted, sqlsyntax.TokenVariable:
	default:
		return false
	}
	_, k := b.name(i, b.end)
	for depth := 0; k < b.end; k++ {
		switch {
		case b.is(k, "["):
			depth++
		case b.is(k, "]"):
			depth--
		case depth > 0 && !b.is(k, ";"):
		case b.is(k, "."):
			k++
		default:
			return b.is(k, ":=", "=")
		}
	}
	return false
}

func (b *builder) plStatement(a *arm, parent, depth int) {
	if b.tooDeep(a, depth) {
		return
	}
	i, label := b.pos, ""
	if b.is(i, "<<") && b.is(i+2, ">>") {
		names, _ := b.name(i+1, i+2)
		label = strings.Join(names, "")
		b.pos += 3
	}
	first := len(b.out.Statements)
	switch k := b.pos; {
	case b.plAssigns(k):
		b.pos = b.semicolon(k)
		b.statement("assign", parent, a, i, b.pos)
		value := b.find(k, b.pos, ":=", "=")
		b.pair(k, b.pos)
		b.level(k, value, env{arm: a}, &query{})
		b.level(value+1, b.pos, env{arm: a}, &query{verb: "SELECT"})
	case b.is(k, "DECLARE", "BEGIN"):
		b.plBlock(a, parent, depth, i)
	case b.is(k, "IF"):
		b.plIf(a, parent, depth, i)
	case b.is(k, "CASE"):
		b.plCase(a, parent, depth, i)
	case b.is(k, "LOOP", "WHILE", "FOR", "FOREACH"):
		b.plLoop(a, parent, depth, i)
	case plKinds[b.key(k)] != "":
		b.plSimple(a, parent, i)
	default:
		b.pos = b.semicolon(k)
		b.sqlStatement(a, parent, k, b.pos)
	}
	if label != "" && len(b.out.Statements) > first {
		b.out.Statements[first].Label = label
	}
}

// plEnd consumes END [word] [label] ; of the statement opened at i. On a
// mismatch it stays put, so that an outer statement can still close.
func (b *builder) plEnd(i int, word string) {
	k := b.pos
	ok := b.is(k, "END") && k < b.end
	if word != "" {
		k++
		ok = ok && b.is(k, word)
	} else {
		ok = ok && !b.is(k+1, "IF", "LOOP", "CASE")
	}
	if !ok {
		b.problem("unclosed_"+map[string]string{"": "block", "IF": "if", "LOOP": "loop", "CASE": "case"}[word], i, i+1)
		return
	}
	if k++; k < b.end && (b.kind(k) == sqlsyntax.TokenWord || b.kind(k) == sqlsyntax.TokenQuoted) {
		k++
	}
	if k < b.end && !b.is(k, ";") {
		b.problem("expected_semicolon", k, k+1)
	}
	b.pos = k
}

// plHeader returns the end of an expression that a keyword must close before
// the next semicolon.
func (b *builder) plHeader(i int, word string) (int, bool) {
	end := b.semicolon(i)
	k := b.find(i, end, word)
	if k == end {
		b.problem("expected_"+strings.ToLower(word), i, end)
		return end, false
	}
	return k, true
}

func (b *builder) plBlock(a *arm, parent, depth, start int) {
	s := b.statement("block", parent, a, start, start)
	for b.is(b.pos, "DECLARE") {
		b.pos++
		for b.pos < b.end && !b.is(b.pos, "BEGIN", "DECLARE") {
			b.plDeclaration(a, s)
		}
	}
	p := b.decide("exception", a, start, start, start)
	body := b.add(p, "body", 0, 0)
	if !b.is(b.pos, "BEGIN") || b.pos >= b.end {
		body.skip = true
		b.problem("expected_begin", start, start+1)
		return
	}
	b.pos++
	b.plList(body, s, depth+1)
	body.start, body.end = start, b.pos
	if body.skip = !b.is(b.pos, "EXCEPTION") || b.pos >= b.end; !body.skip {
		b.pos++
		others := false
		for b.pos < b.end && b.is(b.pos, "WHEN") {
			from := b.pos
			then, ok := b.plHeader(from+1, "THEN")
			h := b.add(p, "handler", from+1, then)
			for k := from + 1; k < then; k++ {
				switch t := b.toks[k]; {
				case b.is(k, "OR", "SQLSTATE"):
				case t.Kind == sqlsyntax.TokenString && b.is(k-1, "SQLSTATE"), t.Kind == sqlsyntax.TokenWord:
					h.conditions = append(h.conditions, strings.ToLower(t.Text))
					others = others || t.Key == "OTHERS"
				}
			}
			if b.pos = then; ok {
				b.pos++
			}
			b.plList(h, s, depth+1)
			h.start, h.end = from, b.pos
		}
		if !others {
			b.addImplicit(p, "unhandled")
		}
	}
	b.plEnd(start, "")
	p.end = b.pos
	b.close(s, b.pos)
}

func (b *builder) plDeclaration(a *arm, parent int) {
	i := b.pos
	if b.is(i, ";") {
		b.pos++
		return
	}
	end := b.semicolon(i)
	b.pos = min(end+1, b.end)
	e := env{arm: a}
	kind, value, verb := "declare", b.find(i, end, ":=", "=", "DEFAULT"), "SELECT"
	if c := b.find(i, min(i+4, end), "CURSOR"); c < min(i+4, end) {
		kind, value, verb = "declare_cursor", b.find(c, end, "FOR", "IS"), ""
	}
	b.statement(kind, parent, a, i, end)
	b.pair(i, end)
	// table.column%TYPE and table%ROWTYPE depend on the table.
	for k := i + 1; k < value; k++ {
		if b.is(k, "%") && b.is(k+1, "TYPE", "ROWTYPE") {
			name, from := []string{}, k-1
			for from > i+2 && b.is(from-1, ".") {
				from -= 2
			}
			if name, _ = b.name(from, k); b.is(k+1, "TYPE") {
				name = name[:max(0, len(name)-1)]
			}
			if len(name) > 0 {
				b.access(Access{Mode: "type", Op: strings.ToLower(b.key(k + 1)), Kind: "relation", Name: name}, from, k, e)
			}
		}
	}
	// A type or the parameters of a cursor.
	for k := i; k < value; k++ {
		if b.is(k, "(") {
			k = b.list(k, value) - 1
		}
	}
	if value < end {
		b.level(value+1, end, e, &query{verb: verb})
	}
}

func (b *builder) plIf(a *arm, parent, depth, start int) {
	p := b.decide("if", a, start, start, start)
	s := b.statement("if", parent, a, start, start)
	role, from := "then", start
	for {
		cond := b.pos + 1
		then, ok := b.plHeader(cond, "THEN")
		b.analyze(cond, then, env{arm: a}, "SELECT")
		t := b.add(p, role, cond, then)
		if b.pos = then; ok {
			b.pos++
		}
		b.plList(t, s, depth+1)
		t.start, t.end = from, b.pos
		if from, role = b.pos, "elsif"; !b.is(b.pos, "ELSIF", "ELSEIF") || b.pos >= b.end {
			break
		}
	}
	b.plElse(p, s, depth)
	b.plEnd(start, "IF")
	p.end = b.pos
	b.close(s, b.pos)
}

func (b *builder) plElse(p *point, s, depth int) {
	from := b.pos
	if !b.is(from, "ELSE") || from >= b.end {
		b.addImplicit(p, "else")
		return
	}
	b.pos++
	e := b.add(p, "else", 0, 0)
	b.plList(e, s, depth+1)
	e.start, e.end = from, b.pos
}

// plCase is the CASE statement. Without ELSE its implicit branch raises
// case_not_found, unlike a CASE expression, which yields NULL.
func (b *builder) plCase(a *arm, parent, depth, start int) {
	b.seen[b.pos] = true
	first, ok := b.plHeader(b.pos+1, "WHEN")
	s := b.statement("case", parent, a, start, start)
	b.analyze(b.pos+1, first, env{arm: a}, "SELECT")
	p := b.decide("case", a, start, b.pos+1, first)
	for b.pos = first; ok && b.pos < b.end && b.is(b.pos, "WHEN"); {
		from := b.pos
		then, closed := b.plHeader(from+1, "THEN")
		b.analyze(from+1, then, env{arm: a}, "SELECT")
		w := b.add(p, "when", from+1, then)
		if b.pos = then; closed {
			b.pos++
		}
		b.plList(w, s, depth+1)
		w.start, w.end = from, b.pos
	}
	b.plElse(p, s, depth)
	b.plEnd(start, "CASE")
	p.end = b.pos
	b.close(s, b.pos)
}

func (b *builder) plLoop(a *arm, parent, depth, start int) {
	head := b.pos
	loop, ok := b.plHeader(head, "LOOP")
	kind := strings.ToLower(b.key(head))
	p := b.decide("loop", a, start, head, loop)
	if kind == "for" {
		kind = b.plFor(head+1, loop, a)
	} else {
		b.analyze(head+1, loop, env{arm: a}, "SELECT")
	}
	s := b.statement(kind, parent, a, start, start)
	body := b.add(p, "body", 0, 0)
	body.context = kind == "loop" // LOOP without a header always runs
	if b.pos = loop; ok {
		b.pos++
	}
	b.plList(body, s, depth+1)
	if !body.context {
		b.addImplicit(p, "zero")
	}
	b.plEnd(start, "LOOP")
	body.start, body.end, p.end = start, b.pos, b.pos
	b.close(s, b.pos)
}

// plFor tells the five FOR loops apart and analyzes what they iterate over.
func (b *builder) plFor(i, loop int, a *arm) string {
	e := env{arm: a}
	in := min(b.find(i, loop, "IN")+1, loop)
	b.pair(i, loop)
	first := in
	for b.is(first, "(") {
		first++
	}
	switch {
	case b.is(in, "EXECUTE"):
		b.level(in, loop, e, &query{verb: "SELECT"})
		return "for_dynamic"
	case b.find(in, loop, "..") < loop:
		b.level(in, loop, e, &query{verb: "SELECT"})
		return "for_range"
	case sqlKinds[b.key(first)] != "" || b.is(first, "WITH"):
		b.level(in, loop, e, &query{})
		return "for_query"
	}
	// A bound cursor, whose arguments look like a call.
	if _, next := b.name(in, loop); next < loop {
		b.level(next, loop, e, &query{})
	}
	return "for_cursor"
}

func (b *builder) plSimple(a *arm, parent, start int) {
	i := b.pos
	key := b.key(i)
	b.pos = b.semicolon(i)
	kind, from, verb := plKinds[key], i+1, "SELECT"
	e := env{arm: a}
	switch key {
	case "RETURN":
		switch {
		case b.is(i+1, "NEXT"):
			kind, from = "return_next", i+2
		case b.is(i+1, "QUERY"):
			kind, from, verb = "return_query", i+2, ""
		}
	case "FETCH", "MOVE":
		// The direction may hold any integer expression.
		verb = "" // FROM names a cursor
		if b.is(from, "ABSOLUTE", "RELATIVE", "FORWARD", "BACKWARD") {
			from++
		}
	case "GET", "CLOSE", "NULL", "COMMIT", "ROLLBACK":
		from = b.pos
	case "OPEN":
		if q := b.find(i+1, b.pos, "FOR"); q < b.pos {
			from, verb = q+1, ""
		} else {
			_, from = b.name(i+1, b.pos)
		}
	case "EXECUTE":
		from = i
	case "EXIT", "CONTINUE":
		when := b.find(i+1, b.pos, "WHEN")
		b.statement(kind, parent, a, start, b.pos)
		if when < b.pos {
			b.analyze(when+1, b.pos, e, "SELECT")
			p := b.decide(kind, a, start, i+1, when)
			p.end = b.pos
			t := b.add(p, "taken", when+1, b.pos)
			t.start, t.end = start, b.pos
			b.addImplicit(p, "not_taken")
		}
		return
	}
	b.statement(kind, parent, a, start, b.pos)
	b.analyze(from, b.pos, e, verb)
}
