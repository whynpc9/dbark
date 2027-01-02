package sqlsyntax

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Token kinds of the procedural token stream. TokenBad marks text that the
// source server would not accept or whose meaning is unknown. Its Text is a
// reason code, never source text.
const (
	TokenWord     = "word"
	TokenQuoted   = "quoted"   // delimited identifier
	TokenVariable = "variable" // T-SQL @x and @@x, PostgreSQL $1
	TokenNumber   = "number"
	TokenString   = "string"
	TokenNational = "national_string"
	TokenEscape   = "escape_string" // E, B, X or U& prefix. Text is not decoded
	TokenDollar   = "dollar_string"
	TokenSymbol   = "symbol"
	TokenBad      = "bad"
)

// MaxBytes bounds one definition for both the view and procedural grammars.
const MaxBytes = maxBytes

const pgOperator = "+-*/<>=~!@#%^&|`?"

// Token is one lexeme of a procedural definition. Key is the uppercase ASCII
// keyword or the punctuation, and is empty for quoted text and non-ASCII words.
type Token struct {
	Span
	Kind, Text, Key string
}

// Modes carries the session options that change tokenization. The zero value
// is QUOTED_IDENTIFIER ON and standard_conforming_strings=on.
type Modes struct {
	QuotedIdentifierOff bool
}

// Tokens splits a whole procedural definition. It shares quoting, comments and
// keyword folding with the view lexer, but accepts variables, dollar quoting
// and every operator, and reports bad text in the stream instead of stopping.
// The view grammar and TokenDigest do not use this mode.
func Tokens(d Dialect, sql string, m Modes) []Token {
	l := procedural{lexer: lexer{Source: Source{Dialect: d, SQL: sql}}, modes: m}
	var out []Token
	for {
		t, ok := l.token()
		if !ok {
			return out
		}
		out = append(out, t)
	}
}

type procedural struct {
	lexer
	modes Modes
}

func (l *procedural) token() (t Token, ok bool) {
	defer func() {
		if v := recover(); v != nil {
			r, is := v.(rejected)
			if !is {
				panic(v)
			}
			// An unterminated comment or quote has consumed the whole rest.
			t, ok = Token{Span: r.span, Kind: TokenBad, Text: r.reason}, true
		}
	}()
	s := l.SQL
	for l.pos < len(s) {
		if strings.HasPrefix(s[l.pos:], "--") {
			if n := strings.IndexAny(s[l.pos:], "\r\n"); n >= 0 {
				l.pos += n
			} else {
				l.pos = len(s)
			}
			continue
		}
		if strings.HasPrefix(s[l.pos:], "/*") {
			l.comment()
			continue
		}
		r, n := utf8.DecodeRuneInString(s[l.pos:])
		if !l.blank(r) {
			return l.lexeme(r, n), true
		}
		l.pos += n
	}
	return Token{}, false
}

// SQL Server's set was measured over the whole BMP on 2022 CU27. It includes
// most control characters and U+200B. U+0003 is ambiguous there, so it is bad.
func (l *procedural) blank(r rune) bool {
	if l.Dialect == PostgreSQL {
		return strings.ContainsRune(" \t\n\r\f\v", r)
	}
	switch {
	case r >= 1 && r <= ' ':
		return r != 3
	case r >= 0x2000 && r <= 0x200B:
		return true
	}
	switch r {
	case 0x85, 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000:
		return true
	}
	return false
}

func (l *procedural) part(r rune) bool {
	if r >= '0' && r <= '9' || r == '_' || r == '$' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
		return true
	}
	if r < utf8.RuneSelf || r == utf8.RuneError {
		return l.Dialect == SQLServer && strings.ContainsRune("@#", r)
	}
	// PostgreSQL treats every high byte, even a no-break space, as a letter.
	return l.Dialect == PostgreSQL || unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r)
}

func (l *procedural) lexeme(r rune, width int) Token {
	s, start := l.SQL, l.pos
	pg := l.Dialect == PostgreSQL
	peek := func(i int) byte {
		if start+i < len(s) {
			return s[start+i]
		}
		return 0
	}
	shared := func(end byte, kind string, prefix int) Token {
		l.pos += prefix + 1
		t := l.quoted(start, end, kind)
		return Token{Span: t.Span, Kind: kind, Text: t.text}
	}
	switch {
	case r == 0 || r == utf8.RuneError && width <= 1:
		l.pos += max(width, 1)
		return Token{Span: Span{start, l.pos}, Kind: TokenBad, Text: "encoding"}
	case r == '\'':
		return shared('\'', TokenString, 0)
	case r == '"' && !pg && l.modes.QuotedIdentifierOff:
		return shared('"', TokenString, 0)
	case r == '"':
		return shared('"', TokenQuoted, 0)
	case r == '[' && !pg:
		return shared(']', TokenQuoted, 0)
	case (r == 'N' || r == 'n') && peek(1) == '\'':
		return shared('\'', TokenNational, 1)
	case pg && strings.ContainsRune("eE", r) && peek(1) == '\'':
		return l.escaped(start)
	case pg && strings.ContainsRune("bBxX", r) && peek(1) == '\'':
		return shared('\'', TokenEscape, 1)
	case pg && (r == 'U' || r == 'u') && peek(1) == '&' && peek(2) == '\'':
		return shared('\'', TokenEscape, 2)
	case pg && (r == 'U' || r == 'u') && peek(1) == '&' && peek(2) == '"':
		// The name depends on an optional UESCAPE clause. Do not guess it.
		t := shared('"', TokenQuoted, 2)
		t.Kind, t.Text = TokenBad, "unicode_identifier"
		return t
	case pg && r == '$':
		return l.dollar(start)
	case r >= '0' && r <= '9' || r == '.' && digit(peek(1)):
		return l.number(start)
	case l.part(r):
		kind := TokenWord
		if r == '@' {
			kind = TokenVariable
		}
		for ok := true; ok && l.pos < len(s); {
			r, n := utf8.DecodeRuneInString(s[l.pos:])
			if ok = l.part(r) && !(r == utf8.RuneError && n <= 1); ok {
				l.pos += n
			}
		}
		t := Token{Span: Span{start, l.pos}, Kind: kind, Text: s[start:l.pos]}
		if kind == TokenWord && isASCII(t.Text) {
			t.Key = strings.ToUpper(t.Text)
		}
		return t
	}
	return l.symbol(r, width)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func (l *procedural) symbol(r rune, width int) Token {
	s, start := l.SQL, l.pos
	l.pos += width
	pg := l.Dialect == PostgreSQL
	switch {
	case strings.HasPrefix(s[start:], "::"), pg && (strings.HasPrefix(s[start:], ":=") || strings.HasPrefix(s[start:], "..")):
		l.pos = start + 2
	case pg && strings.ContainsRune(pgOperator, r):
		for l.pos < len(s) && strings.IndexByte(pgOperator, s[l.pos]) >= 0 &&
			!strings.HasPrefix(s[l.pos:], "--") && !strings.HasPrefix(s[l.pos:], "/*") {
			l.pos++
		}
		// A multi-character operator ends in a sign only with one of these.
		if !strings.ContainsAny(s[start:l.pos], "~!@#%^&|`?") {
			for l.pos > start+1 && (s[l.pos-1] == '+' || s[l.pos-1] == '-') {
				l.pos--
			}
		}
	case pg && strings.ContainsRune("(),;.:[]{}\\", r):
	// SQL Server accepts "> =" for ">=". Single characters keep both equal.
	case !pg && (strings.ContainsRune("(),;.:{}+-*/<>=!%^&|~\\", r) || unicode.Is(unicode.Sc, r)):
	default:
		return Token{Span: Span{start, l.pos}, Kind: TokenBad, Text: "unsupported_token"}
	}
	return Token{Span: Span{start, l.pos}, Kind: TokenSymbol, Text: s[start:l.pos], Key: s[start:l.pos]}
}

func (l *procedural) number(start int) Token {
	s := l.SQL
	digits := func(hex bool) {
		for l.pos < len(s) && (digit(s[l.pos]) || s[l.pos] == '_' && l.Dialect == PostgreSQL ||
			hex && strings.IndexByte("abcdefABCDEF", s[l.pos]) >= 0) {
			l.pos++
		}
	}
	if s[l.pos] == '0' && l.pos+1 < len(s) && strings.IndexByte("xXoObB", s[l.pos+1]) >= 0 &&
		(l.Dialect == PostgreSQL || s[l.pos+1]|0x20 == 'x') {
		l.pos += 2
		digits(true)
	} else {
		digits(false)
		// "1..10" is an integer range in PL/pgSQL, not two decimals.
		if l.pos < len(s) && s[l.pos] == '.' && !(l.Dialect == PostgreSQL && strings.HasPrefix(s[l.pos:], "..")) {
			l.pos++
			digits(false)
		}
		if l.pos < len(s) && s[l.pos]|0x20 == 'e' {
			exp := l.pos + 1
			if exp < len(s) && (s[exp] == '+' || s[exp] == '-') {
				exp++
			}
			if exp < len(s) && digit(s[exp]) {
				l.pos = exp
				digits(false)
			}
		}
	}
	return Token{Span: Span{start, l.pos}, Kind: TokenNumber, Text: s[start:l.pos]}
}

func (l *procedural) escaped(start int) Token {
	s := l.SQL
	for l.pos = start + 2; l.pos < len(s); l.pos++ {
		switch {
		case s[l.pos] == '\\':
			l.pos++
		case s[l.pos] == '\'' && strings.HasPrefix(s[l.pos+1:], "'"):
			l.pos++
		case s[l.pos] == '\'':
			l.pos++
			return Token{Span: Span{start, l.pos}, Kind: TokenEscape, Text: s[start+2 : l.pos-1]}
		}
	}
	l.pos = len(s)
	reject("unterminated_quote", Span{start, l.pos})
	return Token{}
}

func (l *procedural) dollar(start int) Token {
	s := l.SQL
	i := start + 1
	if i < len(s) && digit(s[i]) {
		for i < len(s) && digit(s[i]) {
			i++
		}
		l.pos = i
		return Token{Span: Span{start, i}, Kind: TokenVariable, Text: s[start:i]}
	}
	for i < len(s) && s[i] != '$' && (s[i] == '_' || s[i] >= utf8.RuneSelf || digit(s[i]) || s[i]|0x20 >= 'a' && s[i]|0x20 <= 'z') {
		i++
	}
	if i == len(s) || s[i] != '$' {
		l.pos = start + 1
		return Token{Span: Span{start, l.pos}, Kind: TokenBad, Text: "unsupported_token"}
	}
	tag := s[start : i+1]
	end := strings.Index(s[i+1:], tag)
	if end < 0 {
		l.pos = len(s)
		reject("unterminated_quote", Span{start, l.pos})
	}
	l.pos = i + 1 + end + len(tag)
	return Token{Span: Span{start, l.pos}, Kind: TokenDollar, Text: s[i+1 : i+1+end]}
}

// Advance moves a position that is known at from to the later offset to.
func Advance(sql string, from, to, line, column int) (int, int) {
	// A line break split by the two calls would otherwise count twice.
	if from > 0 && from < to && sql[from-1] == '\r' && sql[from] == '\n' {
		from++
	}
	return advancePosition(sql[from:to], line, column)
}
