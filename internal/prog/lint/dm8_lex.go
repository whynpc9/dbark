package lint

import (
	"strings"
	"unicode/utf8"
)

type kind int

const (
	eof    kind = iota
	word        // unquoted. key is upper case, as the server folds it
	quoted      // text is the exact name
	number
	str
	symbol
)

type token struct {
	kind      kind
	key, text string
	line, col int
}

func (t token) is(keys ...string) bool {
	if t.kind != word && t.kind != symbol {
		return false
	}
	for _, k := range keys {
		if t.key == k {
			return true
		}
	}
	return false
}

// stop ends the analysis at a position that cannot be understood.
type stop struct{}

type lexer struct {
	trigger   bool
	s         string
	pos       int
	line, col int
	out       []token
	found     []Finding
}

// Longest first. DM8 operators outside this list are refused.
var symbols = []string{":=", ":", "=>", "||", "<=", ">=", "<>", "!=", "..", "(", ")", ",", ";", ".", "+", "-", "*", "/", "%", "=", "<", ">"}

func (l *lexer) advance(n int) {
	for _, r := range l.s[l.pos : l.pos+n] {
		if l.col++; r == '\n' {
			l.line, l.col = l.line+1, 1
		}
	}
	l.pos += n
}

func (l *lexer) fail(code string) {
	l.found = append(l.found, Finding{Code: code, Line: l.line, Column: l.col})
	panic(stop{})
}

// tokens follows the measured DM8 lexer, and refuses every construct that
// another reader could split differently: nested comment openers, // comments,
// backslashes in strings, alternative quotes and invisible characters.
func (l *lexer) tokens() {
	l.line, l.col = 1, 1
	if !utf8.ValidString(l.s) {
		l.fail("invalid_encoding")
	}
	for l.pos < len(l.s) {
		rest := l.s[l.pos:]
		r, n := utf8.DecodeRuneInString(rest)
		switch {
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			l.advance(1)
		case strings.HasPrefix(rest, "--"):
			l.lineComment(rest)
		case strings.HasPrefix(rest, "/*"):
			l.blockComment(rest)
		case strings.HasPrefix(rest, "//"):
			l.fail("ambiguous_comment") // a comment here, a division in other dialects
		case r == '\'':
			l.literal(0)
		case (r == 'N' || r == 'n') && strings.HasPrefix(rest[1:], "'"):
			l.literal(1)
		case r == '"':
			l.identifier()
		case r >= '0' && r <= '9':
			l.number(rest)
		case r == ':' && !strings.HasPrefix(rest, ":=") && !l.trigger && (len(l.out) < 2 || !l.out[1].is("TRIGGER")):
			l.fail("unsupported_character")
		case letter(r):
			i := 1
			for i < len(rest) && (letter(rune(rest[i])) || rest[i] >= '0' && rest[i] <= '9' || rest[i] == '$') {
				i++
			}
			if i < len(rest) && rest[i] == '\'' { // q'[..]', x'..', b'..'
				l.fail("unsupported_literal")
			}
			l.emit(word, strings.ToUpper(rest[:i]), rest[:i], i)
		default:
			for _, s := range symbols {
				if strings.HasPrefix(rest, s) {
					l.emit(symbol, s, s, len(s))
					n = 0
					break
				}
			}
			if n > 0 {
				l.fail("unsupported_character")
			}
		}
	}
	l.out = append(l.out, token{kind: eof, line: l.line, col: l.col})
}

func letter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' }

func (l *lexer) emit(k kind, key, text string, n int) {
	l.out = append(l.out, token{k, key, text, l.line, l.col})
	l.advance(n)
}

// visible refuses characters that make text look different from what it is.
func (l *lexer) visible(text string) {
	for i, r := range text {
		if r < ' ' && r != '\t' && r != '\n' && r != '\r' || r == 0x7F || r >= 0x80 && r < 0xA0 || r == 0x061C || r >= 0x200B && r <= 0x200F ||
			r >= 0x2028 && r <= 0x202E || r >= 0x2060 && r <= 0x206F || r == 0xFEFF {
			l.advance(i)
			l.fail("invisible_character")
		}
	}
}

func (l *lexer) lineComment(rest string) {
	if strings.HasPrefix(rest, "--+") {
		l.fail("optimizer_hint")
	}
	n := strings.IndexAny(rest, "\r\n")
	if n < 0 {
		n = len(rest)
	}
	l.visible(rest[:n])
	l.advance(n)
}

func (l *lexer) blockComment(rest string) {
	if strings.HasPrefix(rest, "/*+") {
		l.fail("optimizer_hint")
	}
	if strings.HasPrefix(rest, "/*!") {
		l.fail("conditional_comment")
	}
	n := strings.Index(rest[2:], "*/")
	if n < 0 {
		l.fail("unterminated_comment")
	}
	if strings.Contains(rest[2:2+n], "/*") {
		l.fail("nested_comment") // T-SQL nests here, DM8 does not
	}
	l.visible(rest[:n+4])
	l.advance(n + 4)
}

func (l *lexer) literal(prefix int) {
	rest := l.s[l.pos:]
	i := prefix + 1
	for {
		n := strings.IndexByte(rest[i:], '\'')
		if n < 0 {
			l.fail("unterminated_string")
		}
		if i += n + 1; i >= len(rest) || rest[i] != '\'' {
			break
		}
		i++
	}
	if strings.ContainsRune(rest[:i], '\\') {
		l.fail("backslash_in_string") // its meaning depends on a server option
	}
	l.visible(rest[:i])
	l.emit(str, "", "", i)
}

func (l *lexer) identifier() {
	rest := l.s[l.pos:]
	i := 1
	for {
		n := strings.IndexByte(rest[i:], '"')
		if n < 0 {
			l.fail("unterminated_identifier")
		}
		if i += n + 1; i >= len(rest) || rest[i] != '"' {
			break
		}
		i++
	}
	name := strings.ReplaceAll(rest[1:i-1], `""`, `"`)
	if name == "" || strings.ContainsAny(name, "\r\n\t") {
		l.fail("invalid_identifier")
	}
	l.visible(rest[:i])
	l.emit(quoted, "", name, i)
}

// number accepts 1, 1.5 and 1E-3. Two dots belong to a range.
func (l *lexer) number(rest string) {
	digits := func(i int) int {
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		return i
	}
	i := digits(0)
	if strings.HasPrefix(rest[i:], ".") && !strings.HasPrefix(rest[i:], "..") {
		i = digits(i + 1)
	}
	if i < len(rest) && (rest[i] == 'e' || rest[i] == 'E') {
		j := i + 1
		if j < len(rest) && (rest[j] == '+' || rest[j] == '-') {
			j++
		}
		if k := digits(j); k > j {
			i = k
		}
	}
	if i < len(rest) && (letter(rune(rest[i])) || rest[i] == '$') {
		l.fail("invalid_number") // 0xFF or 1abc
	}
	l.emit(number, "", rest[:i], i)
}
