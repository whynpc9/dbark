package sqlsyntax

import "strings"

// ViewDefinition contains only replayable tokens of a supported definition.
// No comments, rejected SQL or arbitrary string constants enter the inventory.
// The catalog independently fingerprints the complete original module.
type ViewDefinition struct {
	Grammar string       `json:"grammar"`
	Tokens  []ViewToken  `json:"tokens,omitempty"`
	Failure *ViewProblem `json:"failure,omitempty"`
}

type ViewToken struct {
	Start  int    `json:"start"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Lexeme string `json:"lexeme"`
}

type ViewProblem struct {
	Start     int    `json:"start"`
	End       int    `json:"end"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	Construct string `json:"construct"`
	Reason    string `json:"reason"`
}

func (v ViewDefinition) Problem(span Span, construct, reason string) *ViewProblem {
	p := &ViewProblem{span.Start, span.End, 1, 1, construct, reason}
	for _, t := range v.Tokens {
		if t.Start == span.Start {
			p.Line, p.Column = t.Line, t.Column
			break
		}
	}
	return p
}

func RejectedView(construct, reason string) ViewDefinition {
	v := ViewDefinition{Grammar: Grammar}
	v.Failure = v.Problem(Span{}, construct, reason)
	return v
}

// Parse can stop at an unsupported WITH before it reaches a dynamic data
// source. Refuse a manual substitution in that case too. A partial token
// stream cannot establish a closed set of dependencies.
func unsafeViewSource(src Source) (out *ViewDefinition) {
	if len(src.SQL) > maxBytes {
		return nil
	}
	defer func() {
		if v := recover(); v != nil {
			problem, ok := v.(rejected)
			if !ok {
				panic(v)
			}
			d := RejectedView("token", problem.reason)
			d.Failure.Start, d.Failure.End = problem.span.Start, problem.span.End
			d.Failure.Line, d.Failure.Column = position(src.SQL[:problem.span.Start])
			out = &d
		}
	}()
	l := lexer{Source: src}
	for {
		t := l.next()
		if t.kind == "eof" {
			return nil
		}
		switch t.key {
		case "OPENQUERY", "OPENDATASOURCE", "OPENROWSET", "OPENXML", "OPENJSON", "EXEC", "EXECUTE":
			v := RejectedView(t.key, "dynamic_source")
			v.Failure.Start, v.Failure.End = t.Start, t.End
			v.Failure.Line, v.Failure.Column = position(src.SQL[:t.Start])
			return &v
		}
	}
}

const CallGrammar = Grammar + "_prereq_v1"

func FreezeView(src Source) ViewDefinition { return freezeView(src, false) }

func FreezeViewCalls(src Source) ViewDefinition {
	v := freezeView(src, src.Dialect == SQLServer)
	if src.Dialect == SQLServer && v.Failure != nil {
		// An opaque definition retains the old error and offsets. A v5
		// inventory must replay byte-for-byte under its original grammar.
		return FreezeView(src)
	}
	return v
}

func freezeView(src Source, calls bool) ViewDefinition {
	src.Kind = View
	tree, err := parse(src, calls)
	if err != nil {
		r := err.(*Rejection)
		if unsafe := unsafeViewSource(src); unsafe != nil {
			return *unsafe
		}
		// Only public grammar keywords may be copied from a rejection.
		construct := r.Reason
		switch word := strings.ToUpper(src.SQL[r.Start:r.End]); word {
		case "ROW_NUMBER", "RANK", "LAG", "LEAD", "GETDATE", "NEWID", "CURRENT_TIMESTAMP", "WITH", "SELECT", "EXISTS", "UNION", "EXCEPT", "INTERSECT", "DISTINCT", "TOP", "LIMIT", "OFFSET", "OVER", "WINDOW", "GROUP", "ORDER", "HAVING", "APPLY", "LATERAL", "CROSS", "FULL", "RIGHT", "LIKE", "IN", "BETWEEN", "COLLATE", "SCHEMABINDING", "MATERIALIZED":
			construct = word
		}
		return ViewDefinition{Grammar: Grammar, Failure: &ViewProblem{r.Start, r.End, r.Line, r.Column, construct, r.Reason}}
	}
	l := lexer{Source: src}
	v := ViewDefinition{Grammar: Grammar}
	if calls && len(tree.Query.Calls()) != 0 {
		v.Grammar = CallGrammar
	}
	pos, line, col := 0, 1, 1
	for {
		t := l.next()
		if t.kind == "eof" {
			return v
		}
		line, col = advancePosition(src.SQL[pos:t.Start], line, col)
		pos = t.Start
		if t.kind == "string" || t.kind == "national_string" {
			switch t.text {
			case "", " ", "-", "/", ":", ".", ",", "_":
			default:
				return ViewDefinition{Grammar: Grammar, Failure: &ViewProblem{t.Start, t.End, line, col, t.kind, "literal_requires_review"}}
			}
		}
		v.Tokens = append(v.Tokens, ViewToken{t.Start, line, col, src.SQL[t.Start:t.End]})
	}
}

// Query always re-parses untrusted artifacts, including override input.
// Retain original offsets even across multi-byte comments.
func (v ViewDefinition) Query(d Dialect) *Query {
	calls := v.Grammar == CallGrammar && d == SQLServer
	if !calls && v.Grammar != Grammar || v.Failure != nil || len(v.Tokens) == 0 || len(v.Tokens) > maxTokens {
		return nil
	}
	var b strings.Builder
	for _, t := range v.Tokens {
		if t.Start < b.Len() || t.Start > maxBytes-len(t.Lexeme) || t.Line < 1 || t.Column < 1 || t.Lexeme == "" {
			return nil
		}
		b.WriteString(strings.Repeat(" ", t.Start-b.Len()))
		b.WriteString(t.Lexeme)
	}
	src := Source{Kind: View, Dialect: d, SQL: b.String()}
	tree, err := parse(src, calls)
	if err != nil {
		return nil
	}
	l := lexer{Source: src}
	for _, t := range v.Tokens {
		tok := l.next()
		if tok.Start != t.Start || tok.End != t.Start+len(t.Lexeme) {
			return nil
		}
	}
	return tree.Query
}

func (q *Query) Calls() []*Expr {
	var out []*Expr
	var visit func(*Expr)
	visit = func(e *Expr) {
		if e == nil {
			return
		}
		if e.Kind == "call" {
			out = append(out, e)
		}
		for _, a := range e.Args {
			visit(a)
		}
	}
	for _, p := range q.Select {
		visit(p.Expr)
	}
	for _, j := range q.Joins {
		visit(j.On)
	}
	visit(q.Where)
	for _, e := range q.GroupBy {
		visit(e)
	}
	return out
}
