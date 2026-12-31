package sqlsyntax

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TokenDigest pins opaque, rejected definitions without keeping their text.
// Whitespace between tokens is immaterial. Text inside a literal, quoted
// identifier or token is preserved. Fall back to exact bytes on lexer errors.
func TokenDigest(src Source) (digest string) {
	raw := func() string {
		sum := sha256.Sum256([]byte(src.SQL))
		return hex.EncodeToString(sum[:])
	}
	if len(src.SQL) > maxBytes {
		return raw()
	}
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(rejected); !ok {
				panic(v)
			}
			digest = raw()
		}
	}()
	l := lexer{Source: src}
	h := sha256.New()
	for {
		t := l.next()
		if t.kind == "eof" {
			break
		}
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(t.End-t.Start)))
		h.Write([]byte(src.SQL[t.Start:t.End]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

const (
	maxBytes  = 1 << 20
	maxTokens = 4096
	maxDepth  = 64
)

type token struct {
	Span
	kind string // word, quoted, symbol, number, string, national_string, eof
	text string
	key  string // ASCII keywords and punctuation only, never quoted tokens
}

type lexer struct {
	Source
	pos, count int
}

// Stop at the first error. Only Parse recovers this private control signal.
type rejected struct {
	reason string
	span   Span
}

func reject(reason string, at Span) { panic(rejected{reason, at}) }

func (l *lexer) next() token {
	s := l.SQL
	for l.pos < len(s) {
		switch {
		case strings.HasPrefix(s[l.pos:], "--"):
			if n := strings.IndexAny(s[l.pos:], "\r\n"); n >= 0 {
				l.pos += n
			} else {
				l.pos = len(s)
			}
		case strings.HasPrefix(s[l.pos:], "/*"):
			l.comment()
		case strings.IndexByte(" \t\r\n\f", s[l.pos]) >= 0:
			l.pos++
		default:
			l.count++
			if l.count > maxTokens {
				reject("token_limit", Span{l.pos, l.pos})
			}
			return l.scan()
		}
	}
	return token{Span: Span{l.pos, l.pos}, kind: "eof"}
}

func (l *lexer) comment() {
	start := l.pos
	l.pos += 2
	depth := 1
	for l.pos < len(l.SQL) {
		switch {
		case strings.HasPrefix(l.SQL[l.pos:], "/*"):
			depth++
			l.pos += 2
		case strings.HasPrefix(l.SQL[l.pos:], "*/"):
			depth--
			l.pos += 2
			if depth == 0 {
				return
			}
		default:
			l.pos++
		}
	}
	reject("unterminated_comment", Span{start, l.pos})
}

func digit(b byte) bool { return b >= '0' && b <= '9' }

func (l *lexer) scan() token {
	s, start := l.SQL, l.pos
	r, width := utf8.DecodeRuneInString(s[start:])
	l.pos += width
	switch r {
	case '[', '"', '\'':
		if r == '[' && l.Dialect != SQLServer {
			reject("dialect_quote", Span{start, l.pos})
		}
		if r == '\'' {
			return l.quoted(start, '\'', "string")
		}
		if r == '[' {
			return l.quoted(start, ']', "quoted")
		}
		return l.quoted(start, '"', "quoted")
	case 'N', 'n':
		if l.pos < len(s) && s[l.pos] == '\'' {
			if l.Dialect != SQLServer {
				reject("dialect_quote", Span{start, l.pos})
			}
			l.pos++
			return l.quoted(start, '\'', "national_string")
		}
	}
	if r == '_' || unicode.IsLetter(r) {
		ascii := r < utf8.RuneSelf
		for l.pos < len(s) {
			r, n := utf8.DecodeRuneInString(s[l.pos:])
			if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				break
			}
			ascii = ascii && r < utf8.RuneSelf
			l.pos += n
		}
		t := token{Span: Span{start, l.pos}, kind: "word", text: s[start:l.pos]}
		// Never recognize a non-ASCII lookalike as a whitelisted function.
		if ascii {
			t.key = strings.ToUpper(t.text)
		}
		return t
	}
	if digit(s[start]) {
		for l.pos < len(s) && digit(s[l.pos]) {
			l.pos++
		}
		if l.pos+1 < len(s) && s[l.pos] == '.' && digit(s[l.pos+1]) {
			l.pos++
			for l.pos < len(s) && digit(s[l.pos]) {
				l.pos++
			}
		}
		if l.pos < len(s) {
			next, n := utf8.DecodeRuneInString(s[l.pos:])
			if unicode.IsLetter(next) || next == '_' || next == '.' {
				reject("number", Span{start, l.pos + n})
			}
		}
		return token{Span: Span{start, l.pos}, kind: "number", text: s[start:l.pos]}
	}
	if l.pos < len(s) {
		switch s[start : l.pos+1] {
		case "<=", ">=", "<>", "!=", "::", "||":
			l.pos++
		}
	}
	key := s[start:l.pos]
	// In PostgreSQL these adjacent signs are part of a single, potentially
	// user-defined operator (for example, %-), not a unary sign on the RHS.
	if l.Dialect == PostgreSQL && (key == "%" || key == "||" || key == "!=") && l.pos < len(s) &&
		(s[l.pos] == '+' || s[l.pos] == '-') && !strings.HasPrefix(s[l.pos:], "--") {
		reject("operator", Span{start, l.pos + 1})
	}
	if key == "::" || key == "||" {
		if l.Dialect != PostgreSQL {
			reject("dialect_operator", Span{start, l.pos})
		}
	} else if !strings.ContainsRune("(),.;=<>+-*/%", r) && key != "!=" {
		reject("unsupported_token", Span{start, l.pos})
	}
	return token{Span{start, l.pos}, "symbol", key, key}
}

func (l *lexer) quoted(start int, end byte, kind string) token {
	s, body := l.SQL, l.pos
	for l.pos < len(s) {
		l.pos++
		if s[l.pos-1] != end {
			continue
		}
		if l.pos < len(s) && s[l.pos] == end {
			l.pos++
			continue
		}
		at := Span{start, l.pos}
		if kind == "quoted" && l.pos-1 == body {
			reject("empty_identifier", at)
		}
		quote := string(end)
		return token{Span: at, kind: kind, text: strings.ReplaceAll(s[body:l.pos-1], quote+quote, quote)}
	}
	reject("unterminated_quote", Span{start, l.pos})
	return token{}
}
