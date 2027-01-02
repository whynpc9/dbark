package lint

import (
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
)

const maxNesting = 64

type symbolKind int

const (
	variable symbolKind = iota
	constant
	record
	cursor
	exception
)

type local struct {
	kind   symbolKind
	fields []string // of a record or cursor, folded
}

type parser struct {
	transitions triggerScope
	in          Input
	toks        []token
	i           int
	found       []Finding
	scopes      []map[string]local
	query       *query
	pend        []pending // names waiting for the end of the outermost query
	loops       int
	nest        int
	catch       int         // inside an exception handler
	clocks      *clockPaths // optional analysis for differential tests
	declaration *DM8Declaration
	guard       *clockGuard // conditions required to reach the current statement
}

func dm8Lint(in Input) []Finding { return dm8Parse(in, nil) }

func dm8Parse(in Input, clocks *clockPaths) []Finding { return parseDeclaration(in, clocks, nil) }

// The extended grammar is selected only by an approved v15 base.
const DM8PrereqRules = "prog_lint_dm8_prereq_v1"

func DM8PrerequisiteDialect() Dialect {
	d := dialects["dm8"]
	d.Rules = DM8PrereqRules
	d.run = func(in Input) []Finding { return parseDeclaration(in, nil, &DM8Declaration{}) }
	return d
}

// Only the actual approved header can supply these clauses. In particular,
// DETERMINISTIC by itself does not permit use in a DEFAULT.
type DM8Declaration struct {
	ForCalculate, Deterministic bool
}

func PrerequisiteDeclaration(in Input) (DM8Declaration, bool) {
	var d DM8Declaration
	if in.Context.LintRules != DM8PrereqRules || in.Context.Target.Kind != inventory.ScalarFunction ||
		in.Functions == nil || len(in.Context.Blockers) != 0 || len(parseDeclaration(in, nil, &d)) != 0 {
		return DM8Declaration{}, false
	}
	return d, true
}

func parseDeclaration(in Input, clocks *clockPaths, declaration *DM8Declaration) (out []Finding) {
	p := &parser{in: in, clocks: clocks, declaration: declaration}
	l := &lexer{s: string(in.SQL), trigger: p.trigger()}
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(stop); !ok {
				panic(v)
			}
			out = append(l.found, p.found...)
		}
	}()
	l.tokens()
	p.toks = l.out
	p.file()
	return p.found
}

func (p *parser) peek() token { return p.toks[p.i] }

func (p *parser) at(n int) token { return p.toks[min(p.i+n, len(p.toks)-1)] }

func (p *parser) next() token {
	t := p.toks[p.i]
	if t.kind != eof {
		if p.declaration != nil && p.declaration.ForCalculate &&
			(t.is("SELECT", "CURSOR", "OPEN", "FETCH", "CLOSE") || dm8ClockAt(p.toks, p.i)) {
			p.fail(t, "calculate_restriction", "calculation functions cannot query tables, use cursors or read clocks")
		}
		if p.clocks != nil && dm8ClockAt(p.toks, p.i) {
			p.clocks.reads = append(p.clocks.reads, p.guard)
		}
		p.i++
	}
	return t
}

func (p *parser) report(t token, code, hint string) {
	f := Finding{Code: code, Line: t.line, Column: t.col, Hint: hint}
	if t.kind == word { // text in double quotes may be a copied T-SQL string
		f.Name = t.text
	}
	if len(p.found) < maxFindings {
		p.found = append(p.found, f)
	}
}

// fail stops: the rest cannot be attributed to anything with certainty.
func (p *parser) fail(t token, code, hint string) {
	p.report(t, code, hint)
	panic(stop{})
}

func (p *parser) accept(keys ...string) bool {
	if p.peek().is(keys...) {
		p.next()
		return true
	}
	return false
}

func (p *parser) expect(key string) token {
	if !p.peek().is(key) {
		p.fail(p.peek(), "syntax", "expected "+key)
	}
	return p.next()
}

func (p *parser) deeper(t token) func() {
	if p.nest++; p.nest > maxNesting {
		p.fail(t, "nesting_limit", "")
	}
	return func() { p.nest-- }
}

// fold is the name that the server compares.
func (p *parser) fold(t token) string {
	if t.kind == word {
		return t.key
	}
	return p.exact(t.text)
}

// exact folds a planned name, which is always created with quotes.
func (p *parser) exact(name string) string {
	if !p.in.Context.Platform.CaseSensitive {
		return strings.ToUpper(name)
	}
	return name
}

func (p *parser) isName(t token) bool {
	return t.kind == quoted || t.kind == word && !dm8Reserved[t.key]
}

func (p *parser) name() token {
	t := p.peek()
	if !p.isName(t) {
		p.fail(t, "syntax", "expected a name")
	}
	return p.next()
}

// forbidden starts statements that no routine from prog may contain.
var forbidden = map[string]string{
	"DROP": "forbidden_statement", "GRANT": "forbidden_statement", "REVOKE": "forbidden_statement", "ALTER": "forbidden_statement",
	"CREATE": "forbidden_statement", "TRUNCATE": "forbidden_statement", "COMMENT": "forbidden_statement", "LOCK": "forbidden_statement", "CALL": "forbidden_statement",
	"RENAME":  "forbidden_statement",
	"EXECUTE": "dynamic_sql", "EXEC": "dynamic_sql", "COMMIT": "transaction_control", "ROLLBACK": "transaction_control",
	"SAVEPOINT": "transaction_control", "INSERT": "dml_in_function", "UPDATE": "dml_in_function", "DELETE": "dml_in_function",
	"MERGE": "dml_in_function", "GOTO": "unsupported_statement", "PRAGMA": "unsupported_statement", "PRINT": "sql_server_syntax",
	"SET": "sql_server_syntax", "REPEAT": "unsupported_statement",
}

var forbiddenHints = map[string]string{"SET": "assign with :=", "PRINT": "a function returns no messages", "REPEAT": "use LOOP with EXIT WHEN",
	"ALTER": "only the planned object may be created", "CREATE": "only the planned object may be created"}

// file accepts exactly one CREATE statement and nothing after it.
func (p *parser) file() {
	kind := "FUNCTION"
	if p.procedure() {
		kind = "PROCEDURE"
	} else if p.trigger() {
		kind = "TRIGGER"
	}
	first := p.peek()
	if first.kind == eof {
		p.fail(first, "empty_file", "")
	}
	if !first.is("CREATE") {
		code := "expected_create"
		if first.is("DROP", "GRANT", "REVOKE", "ALTER", "TRUNCATE", "RENAME", "BEGIN", "DECLARE", "INSERT", "UPDATE", "DELETE", "EXECUTE", "EXEC", "CALL") {
			code = "forbidden_statement"
		}
		p.fail(first, code, "the file starts with CREATE "+kind)
	}
	p.next()
	if t := p.peek(); t.is("OR") {
		p.fail(t, "or_replace", "use plain CREATE. dbark never replaces an object")
	}
	if t := p.peek(); !t.is(kind) {
		p.fail(t, "object_kind", "expected "+kind+" for the planned object")
	}
	p.next()
	p.routineBody()
	for p.accept(";") { // also accept a missing or repeated terminator
	}
	if t := p.peek(); t.kind != eof {
		p.report(t, "extra_statement", "the file holds exactly one object")
	}
}

func (p *parser) routineBody() {
	target := p.in.Context.Target
	name := p.name()
	if p.peek().is(".") {
		p.fail(name, "qualified_reference", "write the object name without a schema")
	}
	if p.fold(name) != p.exact(target.Name) {
		p.report(name, "unplanned_object", "the planned name is "+target.Quoted)
	}
	if p.declaration != nil && !p.trigger() && !p.procedure() && p.accept("FOR") {
		p.expect("CALCULATE")
		p.declaration.ForCalculate = true
		if len(p.in.Context.Relations) > 0 {
			p.fail(name, "calculate_restriction", "a calculation function cannot depend on a table")
		}
	}
	p.scopes = []map[string]local{{}}
	if p.trigger() {
		p.triggerBody()
		return
	}
	p.parameters(target)
	if !p.procedure() {
		if !p.accept("RETURN", "RETURNS") {
			p.fail(p.peek(), "syntax", "expected RETURN")
		}
		at := p.peek()
		if got := p.typeName(); target.Returns == nil || got != target.Returns.Type {
			p.report(at, "return_type", "the planned type is "+returnType(target))
		}
		if t := p.peek(); t.is("DETERMINISTIC") {
			if p.declaration != nil {
				p.declaration.Deterministic = true
			}
			if v := p.in.Context.Source.Volatility; v == nil || !v.Deterministic {
				p.report(t, "deterministic_not_declared", "the source function is not deterministic")
			}
			p.next()
		}
	}
	if t := p.peek(); t.is("AUTHID") {
		p.fail(t, "security_clause", "the security context is fixed by the migration")
	}
	if !p.accept("AS", "IS") {
		p.fail(p.peek(), "unsupported_clause", "expected AS")
	}
	p.scopes = append(p.scopes, map[string]local{})
	p.declarations()
	begin := p.expect("BEGIN")
	if !p.body(begin) && !p.procedure() {
		p.report(begin, "missing_return", "every path must end in RETURN or RAISE")
	}
	if t := p.peek(); p.isName(t) {
		if p.next(); p.fold(t) != p.fold(name) {
			p.report(t, "label_mismatch", "")
		}
	}
}

func returnType(t progctx.Target) string {
	if t.Returns == nil {
		return "unknown"
	}
	return t.Returns.Type
}

func (p *parser) parameters(target progctx.Target) {
	if p.declaration != nil && !p.procedure() && len(target.Parameters) == 0 && p.peek().is("(") && p.at(1).is(")") {
		p.next()
		p.next()
		return
	}
	n := 0
	if p.accept("(") {
		for {
			name := p.name()
			mode := "in"
			dir := p.peek()
			in := p.accept("IN")
			if p.accept("OUT") {
				mode = "out"
				if in {
					mode = "inout"
				}
			}
			at := p.peek()
			got := p.typeName()
			def := p.peek()
			has := p.accept("DEFAULT", ":=")
			if has {
				p.accept("-")
				if t := p.next(); t.kind != number && t.kind != str && !t.is("NULL") {
					p.fail(t, "parameter_default", "a default is a constant")
				}
			}
			p.declare(name, local{kind: variable})
			if n >= len(target.Parameters) {
				p.report(name, "parameter_count", strconv.Itoa(len(target.Parameters))+" parameters are planned")
			} else {
				want := target.Parameters[n]
				if mode != "in" && !p.procedure() || p.procedure() && mode != want.Mode {
					p.report(dir, "parameter_mode", "keep IN and IN OUT as planned")
				}
				if p.fold(name) != want.Name {
					p.report(name, "parameter_name", "the planned name is "+want.Name)
				}
				if got != want.Type {
					p.report(at, "parameter_type", "the planned type is "+want.Type)
				}
				if has != want.HasDefault {
					p.report(def, "parameter_default", "keep the default exactly where the source has one")
				}
			}
			n++
			if !p.accept(",") {
				break
			}
		}
		p.expect(")")
	}
	if n < len(target.Parameters) {
		p.report(p.peek(), "parameter_count", strconv.Itoa(len(target.Parameters))+" parameters are planned")
	}
}

func (p *parser) declare(name token, l local) {
	top := p.scopes[len(p.scopes)-1]
	key := p.fold(name)
	if _, ok := top[key]; ok {
		p.report(name, "duplicate_name", "")
	}
	for _, outer := range p.scopes[:len(p.scopes)-1] {
		if _, ok := outer[key]; ok {
			p.report(name, "shadowed_name", "use a different name than the outer declaration")
		}
	}
	top[key] = l
}

func (p *parser) lookup(key string) (local, bool) {
	for i := len(p.scopes) - 1; i >= 0; i-- {
		if l, ok := p.scopes[i][key]; ok {
			return l, true
		}
	}
	return local{}, false
}

func (p *parser) declarations() {
	for !p.peek().is("BEGIN") {
		t := p.peek()
		switch {
		case t.is("CURSOR"):
			p.next()
			name := p.name()
			if !p.accept("IS", "FOR") {
				p.fail(p.peek(), "unsupported_declaration", "expected CURSOR name IS SELECT")
			}
			fields := p.topQuery(false)
			p.declare(name, local{kind: cursor, fields: fields})
			p.expect(";")
			continue
		case t.is("PROCEDURE", "FUNCTION", "TRIGGER"):
			p.fail(t, "nested_routine", "")
		case t.is("PRAGMA", "TYPE", "SUBTYPE") || !p.isName(t):
			p.fail(t, "unsupported_declaration", "")
		}
		name := p.next()
		if p.accept("EXCEPTION") {
			p.declare(name, local{kind: exception})
			p.expect(";")
			continue
		}
		l := local{kind: variable}
		fixed := p.accept("CONSTANT")
		if fixed {
			l.kind = constant
		}
		if fields, ok := p.anchored(); ok {
			if fields != nil {
				l = local{kind: record, fields: fields}
			}
		} else {
			p.typeName()
		}
		if p.accept("NOT") {
			p.expect("NULL")
		}
		assigned := p.accept(":=", "DEFAULT")
		if assigned {
			p.expression()
			p.settle()
		} else if fixed {
			p.fail(p.peek(), "syntax", "a constant needs a value")
		}
		p.declare(name, l) // after its value, which cannot use it
		p.expect(";")
	}
}

// anchored reads table.column%TYPE, table%ROWTYPE and cursor%ROWTYPE.
func (p *parser) anchored() ([]string, bool) {
	t := p.peek()
	if !p.isName(t) {
		return nil, false
	}
	n := 1
	if p.at(1).is(".") {
		n = 3
	}
	if !p.at(n).is("%") || !p.at(n+1).is("TYPE", "ROWTYPE") {
		return nil, false
	}
	p.next()
	row := p.at(n).is("ROWTYPE")
	if n == 3 {
		p.next()
		col := p.name()
		r, ok := p.relation(t)
		if !ok || row {
			p.report(t, "unknown_relation", "")
		} else if !contains(r, p.fold(col)) {
			p.report(col, "unknown_column", "")
		}
		p.next()
		p.next()
		return nil, true
	}
	p.next()
	p.next()
	if l, ok := p.lookup(p.fold(t)); ok && (l.kind == cursor) == row && l.kind != exception && l.kind != record {
		return l.fields, true
	}
	r, ok := p.relation(t)
	if !ok || !row {
		p.report(t, "unknown_relation", "")
	}
	return append([]string{}, r...), true
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// Types with their number of required and optional arguments.
var dm8Types = map[string][2]int{
	"INT": {0, 0}, "INTEGER": {0, 0}, "BIGINT": {0, 0}, "SMALLINT": {0, 0}, "TINYINT": {0, 0}, "BIT": {0, 0}, "DATE": {0, 0},
	"DECIMAL": {0, 2}, "NUMERIC": {0, 2}, "DEC": {0, 2}, "NUMBER": {0, 2}, "FLOAT": {0, 0}, "REAL": {0, 0}, "DOUBLE": {0, 0},
	"CHAR": {1, 1}, "VARCHAR": {1, 1}, "VARCHAR2": {1, 1}, "BINARY": {1, 1}, "VARBINARY": {1, 1}, "TIME": {0, 1}, "TIMESTAMP": {0, 1}, "DATETIME": {0, 1},
}

// typeName returns the normalized spelling that the plan uses.
func (p *parser) typeName() string {
	t := p.next()
	size, ok := dm8Types[t.key]
	if t.kind != word || !ok {
		p.fail(t, "unsupported_type", "")
	}
	out := t.key
	if t.key == "DOUBLE" && p.accept("PRECISION") {
		out += " PRECISION"
	}
	n := 0
	if p.peek().is("(") {
		p.next()
		var args []string
		for {
			a := p.next()
			if a.kind != number || strings.ContainsAny(a.text, ".eE") {
				p.fail(a, "unsupported_type", "")
			}
			text := a.text
			if unit := p.peek(); unit.is("CHAR", "BYTE") && (t.is("CHAR", "VARCHAR", "VARCHAR2")) {
				p.next()
				text += " " + unit.key
			}
			args = append(args, text)
			if n++; !p.accept(",") {
				break
			}
		}
		p.expect(")")
		out += "(" + strings.Join(args, ",") + ")"
	}
	if n < size[0] || n > size[1] {
		p.report(t, "unsupported_type", "state the length")
	}
	if t.is("TIME", "TIMESTAMP", "DATETIME") && p.accept("WITH") {
		p.expect("TIME")
		p.expect("ZONE")
		out += " WITH TIME ZONE"
	}
	return out
}

// body parses statements up to END and reports whether all paths leave.
func (p *parser) body(begin token) bool {
	defer p.deeper(begin)()
	ends := p.statements("END", "EXCEPTION")
	if p.accept("EXCEPTION") {
		for p.peek().is("WHEN") {
			p.next()
			others := false
			for {
				name := p.name()
				l, declared := p.lookup(p.fold(name))
				if !(declared && l.kind == exception) && !(name.kind == word && dm8Exceptions[name.key]) {
					p.report(name, "unknown_exception", "")
				}
				others = others || name.key == "OTHERS"
				if !p.accept("OR") {
					break
				}
			}
			at := p.expect("THEN")
			p.catch++
			start := p.i
			left := p.statements("WHEN", "END")
			p.catch--
			if others && !p.raised(start, p.i) {
				p.report(at, "hidden_error", "a handler for OTHERS must end in RAISE")
			}
			ends = ends && left
		}
	}
	p.expect("END")
	return ends
}

// raised checks that the last statement between two positions is a RAISE.
func (p *parser) raised(from, to int) bool {
	last := from
	for i := from; i < to-1; i++ {
		if p.toks[i].is(";") {
			last = i + 1
		}
	}
	return p.toks[last].is("RAISE", "RAISE_APPLICATION_ERROR")
}

func (p *parser) statements(until ...string) bool {
	// An early return constrains the remaining statements in this block only.
	outer := p.guard
	defer func() { p.guard = outer }()
	ends := false
	if p.peek().is(until...) {
		p.fail(p.peek(), "syntax", "a block needs at least one statement")
	}
	for !p.peek().is(until...) {
		if t := p.peek(); ends {
			p.report(t, "unreachable_statement", "")
		}
		ends = p.statement()
	}
	return ends
}

// skip ignores a refused statement, so that later errors are still found.
func (p *parser) skip() {
	depth := 0
	for {
		switch t := p.next(); {
		case t.kind == eof:
			p.fail(t, "syntax", "expected ;")
		case t.is("("):
			depth++
		case t.is(")"):
			depth--
		case t.is(";") && depth <= 0:
			return
		}
	}
}

func (p *parser) statement() bool {
	t := p.peek()
	if (p.trigger() || p.procedure()) && t.is("INSERT", "UPDATE", "DELETE") {
		p.write()
		return false
	}
	if p.trigger() && t.is("RETURN") {
		p.fail(t, "trigger_return", "a trigger cannot return a value")
	}
	if p.procedure() {
		switch {
		case t.is("COMMIT", "ROLLBACK"):
			p.next()
			p.expect(";")
			return false
		case t.is("RETURN"):
			p.next()
			p.expect(";")
			return true
		}
	}
	if code, ok := forbidden[t.key]; ok && t.kind == word {
		p.report(t, code, forbiddenHints[t.key])
		p.skip()
		return false
	}
	switch {
	case t.is("BEGIN", "DECLARE"):
		p.scopes = append(p.scopes, map[string]local{})
		if p.accept("DECLARE") {
			p.declarations()
		}
		ends := p.body(p.expect("BEGIN"))
		p.expect(";")
		p.scopes = p.scopes[:len(p.scopes)-1]
		return ends
	case t.is("IF"):
		return p.conditional()
	case t.is("CASE"):
		return p.choice()
	case t.is("LOOP", "WHILE", "FOR"):
		p.loop()
		return false
	case t.is("EXIT", "CONTINUE"):
		if p.next(); p.loops == 0 {
			p.report(t, "outside_loop", "")
		}
		conditional := p.accept("WHEN")
		if conditional {
			p.condition()
		}
		p.expect(";")
		return !conditional
	case t.is("RETURN"):
		p.next()
		if p.peek().is(";") {
			p.report(t, "missing_value", "RETURN needs a value")
		} else {
			p.condition()
		}
		p.expect(";")
		return true
	case t.is("NULL"):
		p.next()
		p.expect(";")
		return false
	case t.is("SELECT", "WITH"):
		p.topQuery(true)
		p.expect(";")
		return false
	case t.is("OPEN", "CLOSE", "FETCH"):
		p.cursorStatement()
		return false
	case t.is("RAISE"):
		if p.next(); p.peek().is(";") {
			if p.catch == 0 {
				p.report(t, "outside_handler", "")
			}
		} else if name := p.name(); !p.peek().is(";") {
			p.fail(name, "unsupported_statement", "")
		} else if l, ok := p.lookup(p.fold(name)); !(ok && l.kind == exception) && !(dm8Exceptions[name.key] && name.key != "OTHERS") {
			p.report(name, "unknown_exception", "")
		}
		p.expect(";")
		return true
	case t.is("RAISE_APPLICATION_ERROR"):
		p.next()
		p.expect("(")
		if p.expression(); p.accept(",") {
			p.expression()
		}
		p.settle()
		p.expect(")")
		p.expect(";")
		return true
	case p.isName(t):
		p.assignment()
		return false
	}
	p.fail(t, "unsupported_statement", "")
	return false
}

func (p *parser) assignment() {
	t := p.peek()
	n := 1
	if p.at(1).is(".") {
		n = 3
	}
	if !p.at(n).is(":=") {
		if p.at(n).is("=") {
			p.fail(t, "sql_server_syntax", "assign with :=")
		}
		p.fail(t, "unsupported_statement", "a function may only assign, branch, query and return")
	}
	p.destination()
	p.expect(":=")
	p.condition()
	p.expect(";")
}

// destination is a place that may receive a value.
func (p *parser) destination() (fields int) {
	name := p.name()
	if p.clocks != nil {
		p.clocks.written[p.fold(name)] = true
	}
	l, ok := p.lookup(p.fold(name))
	field := token{}
	if p.accept(".") {
		field = p.name()
	}
	switch {
	case !ok:
		p.report(name, "unknown_name", "")
	case l.kind == record && field.kind != eof:
		if !contains(l.fields, p.fold(field)) {
			p.report(field, "unknown_column", "")
		}
	case l.kind == record:
		return len(l.fields)
	case l.kind != variable || field.kind != eof:
		p.report(name, "not_assignable", "")
	}
	return 1
}

func (p *parser) conditional() bool {
	defer p.deeper(p.peek())()
	p.expect("IF")
	ends, last := true, false
	after := p.guard
	for {
		start := p.i
		p.condition()
		yes, no := p.clockBranches(p.toks[start:p.i])
		p.expect("THEN")
		p.guard = yes
		ends = p.statements("ELSIF", "ELSEIF", "ELSE", "END") && ends
		p.guard = no
		if ends {
			after = no
		}
		if t := p.peek(); t.is("ELSEIF") {
			p.fail(t, "syntax", "write ELSIF")
		}
		if p.accept("ELSIF") {
			continue
		}
		if p.accept("ELSE") {
			last = true
			ends = p.statements("END") && ends
		}
		break
	}
	p.expect("END")
	p.expect("IF")
	p.expect(";")
	p.guard = after
	return ends && last
}

func (p *parser) choice() bool {
	defer p.deeper(p.peek())()
	p.expect("CASE")
	if !p.peek().is("WHEN") {
		p.expression()
		p.settle()
	}
	ends, last := true, false
	for p.accept("WHEN") {
		p.condition()
		p.expect("THEN")
		ends = p.statements("WHEN", "ELSE", "END") && ends
	}
	if p.accept("ELSE") {
		last = true
		ends = p.statements("END") && ends
	}
	p.expect("END")
	p.expect("CASE")
	p.expect(";")
	return ends && last
}

func (p *parser) loop() {
	t := p.peek()
	defer p.deeper(t)()
	p.scopes = append(p.scopes, map[string]local{})
	switch {
	case p.accept("WHILE"):
		p.condition()
	case p.accept("FOR"):
		name := p.name()
		p.expect("IN")
		if p.peek().is("(") {
			p.next()
			fields := p.topQuery(false)
			p.expect(")")
			p.declare(name, local{kind: record, fields: fields})
			break
		}
		if c := p.peek(); p.isName(c) && p.at(1).is("LOOP") {
			p.next()
			l, ok := p.lookup(p.fold(c))
			if !ok || l.kind != cursor {
				p.report(c, "unknown_name", "expected a cursor")
			}
			p.declare(name, local{kind: record, fields: l.fields})
			break
		}
		p.accept("REVERSE")
		p.expression()
		p.expect("..")
		p.expression()
		p.settle()
		p.declare(name, local{kind: constant})
	}
	p.expect("LOOP")
	p.loops++
	p.statements("END")
	p.loops--
	p.expect("END")
	p.expect("LOOP")
	p.expect(";")
	p.scopes = p.scopes[:len(p.scopes)-1]
}

func (p *parser) cursorStatement() {
	verb := p.next()
	name := p.name()
	l, ok := p.lookup(p.fold(name))
	if !ok || l.kind != cursor {
		p.report(name, "unknown_name", "expected a cursor")
	}
	if verb.is("OPEN") && p.peek().is("FOR") {
		p.fail(p.peek(), "dynamic_sql", "dynamic cursor queries are not allowed")
	}
	if verb.is("FETCH") {
		p.expect("INTO")
		n := 0
		for {
			if n += p.destination(); !p.accept(",") {
				break
			}
		}
		if ok && l.kind == cursor && n != len(l.fields) {
			p.report(verb, "into_count", "the query returns "+strconv.Itoa(len(l.fields))+" columns")
		}
	}
	p.expect(";")
}

// condition is an expression in procedural code, with names settled at once.
func (p *parser) condition() {
	p.expression()
	p.settle()
}
