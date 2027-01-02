package outline

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// maxDepth bounds nested statements, parentheses and CASE expressions.
const maxDepth = 128

type builder struct {
	src    Source
	out    *Outline
	toks   []sqlsyntax.Token
	match  []int // matching parenthesis or END within one statement, or -1
	points []*point
	pos    int          // next token of the statement parser
	end    int          // end of the tokens it may use
	body   int          // first token of the body
	seen   map[int]bool // tokens walked, or known to hold no expression
}

// Build never fails and never executes SQL. Text that it does not understand
// becomes a Problem and makes the outline Partial.
func Build(src Source) *Outline {
	b := &builder{src: src, seen: map[int]bool{}, out: &Outline{
		FormatVersion: FormatVersion, BranchIDVersion: BranchIDVersion,
		Dialect: string(src.Dialect), SourceSHA256: artifact.SHA256([]byte(src.SQL)), Status: Complete,
		Object:     Object{Kind: "unknown", Name: []string{}},
		Statements: []Statement{}, Branches: []Branch{}, Accesses: []Access{},
		Calls: []Call{}, Dynamic: []Dynamic{}, Problems: []Problem{},
	}}
	switch {
	case src.Dialect != sqlsyntax.SQLServer && src.Dialect != sqlsyntax.PostgreSQL:
		b.problemAt("dialect", 0, 0)
	case len(src.SQL) > sqlsyntax.MaxBytes:
		b.problemAt("byte_limit", 0, 0)
	default:
		b.encoding()
		b.toks = b.lex(b.src.SQL)
		if src.Dialect == sqlsyntax.SQLServer {
			b.tsql()
		} else {
			b.postgres()
		}
	}
	b.finish()
	return b.out
}

func (b *builder) pg() bool { return b.src.Dialect == sqlsyntax.PostgreSQL }

func (b *builder) lex(sql string) []sqlsyntax.Token {
	return sqlsyntax.Tokens(b.src.Dialect, sql, sqlsyntax.Modes{QuotedIdentifierOff: b.src.QuotedIdentifierOff})
}

// encoding reports the first invalid byte or NUL and blanks all of them out, so
// that names stay representable in JSON. Offsets do not move.
func (b *builder) encoding() {
	var clean []byte
	for i := 0; i < len(b.src.SQL); {
		r, n := utf8.DecodeRuneInString(b.src.SQL[i:])
		if r == 0 || r == utf8.RuneError && n == 1 {
			if clean == nil {
				clean = []byte(b.src.SQL)
				b.problemAt("encoding", i, i+1)
			}
			clean[i] = '?'
		}
		i += n
	}
	if clean != nil {
		b.src.SQL = string(clean)
	}
}

func (b *builder) finish() {
	for _, t := range b.toks {
		if t.Kind == sqlsyntax.TokenBad {
			b.problemAt(t.Text, t.Start, t.End)
		}
	}
	b.unseen()
	b.assign()
	o := b.out
	for i := range o.Statements {
		o.Statements[i].Branch, o.Statements[i].arm = o.Statements[i].arm.branch(), nil
	}
	for i := range o.Accesses {
		o.Accesses[i].Branch, o.Accesses[i].arm = o.Accesses[i].arm.branch(), nil
	}
	for i := range o.Calls {
		o.Calls[i].Branch, o.Calls[i].arm = o.Calls[i].arm.branch(), nil
	}
	for i := range o.Dynamic {
		o.Dynamic[i].Branch, o.Dynamic[i].arm = o.Dynamic[i].arm.branch(), nil
	}
	slices.SortStableFunc(o.Accesses, func(x, y Access) int { return cmp.Compare(x.At.Start, y.At.Start) })
	slices.SortStableFunc(o.Calls, func(x, y Call) int { return cmp.Compare(x.At.Start, y.At.Start) })
	slices.SortStableFunc(o.Dynamic, func(x, y Dynamic) int { return cmp.Compare(x.At.Start, y.At.Start) })
	slices.SortStableFunc(o.Problems, func(x, y Problem) int { return cmp.Compare(x.At.Start, y.At.Start) })
	b.locate()
	if len(o.Problems) > 0 {
		o.Status = Partial
	}
}

// unseen is the safety net of this package. Whatever could be a branch, a call
// or a subquery must have been walked, or passed to skip on purpose. Anything
// else is an omission here and must not hide behind a complete outline.
func (b *builder) unseen() {
	if len(b.out.Problems) > 0 {
		return
	}
	for k := b.body; k < len(b.toks); k++ {
		if b.seen[k] || b.is(k-1, ".") && b.kind(k) == sqlsyntax.TokenWord {
			continue
		}
		named := b.kind(k-1) == sqlsyntax.TokenQuoted || b.kind(k-1) == sqlsyntax.TokenVariable ||
			b.kind(k-1) == sqlsyntax.TokenWord && !b.reserved(b.key(k-1))
		if b.is(k, "SELECT") || b.is(k, "CASE") && !b.is(k-1, "END") || b.is(k, "(") && named {
			b.problem("not_analyzed", k, k+1)
		}
	}
}

// skip marks text whose grammar allows no expression, such as column lists.
func (b *builder) skip(i, j int) int {
	for k := i; k < j; k++ {
		b.seen[k] = true
	}
	return j
}

// list skips the parenthesized list at i.
func (b *builder) list(i, j int) int { return b.skip(i, b.group(i, j)) }

// key returns the keyword or punctuation at i, or nothing outside the tokens.
func (b *builder) key(i int) string {
	if i < 0 || i >= len(b.toks) {
		return ""
	}
	return b.toks[i].Key
}

func (b *builder) kind(i int) string {
	if i < 0 || i >= len(b.toks) {
		return ""
	}
	return b.toks[i].Kind
}

func (b *builder) is(i int, keys ...string) bool {
	k := b.key(i)
	return k != "" && slices.Contains(keys, k)
}

// at converts the token range [i, j) to byte offsets. See locate for lines.
func (b *builder) at(i, j int) At {
	if i >= len(b.toks) {
		return At{Start: len(b.src.SQL), End: len(b.src.SQL)}
	}
	a := At{Start: b.toks[i].Start, End: b.toks[i].Start}
	if j > i {
		a.End = b.toks[min(j, len(b.toks))-1].End
	}
	return a
}

// locate fills in all lines and columns in one pass over the source.
func (b *builder) locate() {
	var all []*At
	o := b.out
	for i := range o.Statements {
		all = append(all, &o.Statements[i].At)
	}
	for i := range o.Branches {
		all = append(all, &o.Branches[i].At)
	}
	for i := range o.Accesses {
		all = append(all, &o.Accesses[i].At)
	}
	for i := range o.Calls {
		all = append(all, &o.Calls[i].At)
	}
	for i := range o.Dynamic {
		all = append(all, &o.Dynamic[i].At)
	}
	for i := range o.Problems {
		all = append(all, &o.Problems[i].At)
	}
	slices.SortFunc(all, func(x, y *At) int { return cmp.Compare(x.Start, y.Start) })
	offset, line, column := 0, 1, 1
	for _, a := range all {
		line, column = sqlsyntax.Advance(b.src.SQL, offset, a.Start, line, column)
		offset = a.Start
		a.Line, a.Column = line, column
	}
}

func (b *builder) problem(reason string, i, j int) {
	at := b.at(i, j)
	b.problemAt(reason, at.Start, at.End)
}

// maxProblems keeps garbage input from producing an equally large report.
const maxProblems = 100

func (b *builder) problemAt(reason string, start, end int) {
	p := Problem{reason, At{Start: start, End: end}}
	if len(b.out.Problems) < maxProblems && !slices.Contains(b.out.Problems, p) {
		b.out.Problems = append(b.out.Problems, p)
	}
}

func (b *builder) statement(kind string, parent int, a *arm, i, j int) int {
	b.out.Statements = append(b.out.Statements, Statement{Kind: kind, Parent: parent, At: b.at(i, j), arm: a})
	return len(b.out.Statements) - 1
}

// close sets the end of a compound statement once it is known.
func (b *builder) close(stmt, i int) {
	if i > 0 && i <= len(b.toks) {
		s := &b.out.Statements[stmt]
		s.At.End = max(s.At.End, b.toks[i-1].End)
	}
}

// pair matches parentheses and CASE ... END within one statement. An unclosed
// parenthesis extends to the end of the statement, so nothing in it is lost.
func (b *builder) pair(i, j int) {
	if b.match == nil {
		b.match = make([]int, len(b.toks))
	}
	var open []int
	parens := 0
	for k := i; k < j; k++ {
		b.match[k] = -1
		if b.is(k-1, ".") && b.kind(k) == sqlsyntax.TokenWord {
			continue
		}
		switch b.key(k) {
		case "(":
			parens++
			open = append(open, k)
		case "CASE":
			open = append(open, k)
		case "END":
			if n := len(open); n > 0 && b.is(open[n-1], "CASE") {
				b.match[open[n-1]] = k
				open = open[:n-1]
			}
		case ")":
			if parens == 0 {
				b.problem("unbalanced_parenthesis", k, k+1)
				continue
			}
			for b.is(open[len(open)-1], "CASE") {
				open = open[:len(open)-1]
			}
			b.match[open[len(open)-1]] = k
			open = open[:len(open)-1]
			parens--
		}
	}
	for _, k := range open {
		if b.is(k, "(") {
			b.problem("unbalanced_parenthesis", k, k+1)
			b.match[k] = j
		}
	}
}

// group returns the index behind the parenthesis that opens at i. It never
// moves back, and never looks at a parenthesis outside the analyzed range,
// which has no match yet.
func (b *builder) group(i, j int) int {
	if i >= j {
		return i
	}
	return max(min(b.match[i]+1, j), i+1)
}

// analyze records everything inside one statement or expression.
func (b *builder) analyze(i, j int, e env, verb string) {
	if i < j {
		b.pair(i, j)
		b.level(i, j, e, &query{verb: verb})
	}
}

// find returns the first of keys in [i, j) outside parentheses and CASE.
func (b *builder) find(i, j int, keys ...string) int {
	depth, cases := 0, 0
	for ; i < j; i++ {
		if depth == 0 && cases == 0 && b.is(i, keys...) && !b.is(i-1, ".") {
			return i
		}
		switch b.key(i) {
		case "(", "[": // T-SQL brackets are part of a quoted name
			depth++
		case ")", "]":
			depth = max(0, depth-1)
		case "CASE":
			if !b.is(i-1, ".", "END") {
				cases++
			}
		case "END":
			cases = max(0, cases-1)
		}
	}
	return j
}

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}
