package outline

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

type digest = [sha256.Size]byte

// A point is one decision, an arm is one of its alternatives. Arms also carry
// context that is not a branch of its own, see context.
type point struct {
	kind       string
	parent     *arm
	start, end int // token range of the whole decision
	arms       []*arm
	key        digest // conditions tested so far
}

type arm struct {
	point      *point
	role       string
	implicit   bool
	context    bool // contributes to nested ids, but is not a branch
	skip       bool // not even context, such as a block without handlers
	start, end int
	conditions []string
	key        digest
	id         string
}

// outer is the nearest enclosing arm that takes part in ids.
func (a *arm) outer() *arm {
	p := a.point.parent
	for p != nil && p.skip {
		p = p.point.parent
	}
	return p
}

// branch is the id of the innermost real branch at or around a.
func (a *arm) branch() string {
	for a != nil && (a.skip || a.context) {
		a = a.point.parent
	}
	if a == nil {
		return ""
	}
	return a.id
}

func sum(parts ...[]byte) digest {
	h := sha256.New()
	for _, p := range parts {
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(p))))
		h.Write(p)
	}
	return digest(h.Sum(nil))
}

// tokens hashes a token range without whitespace, comments or the case of
// unquoted text. Literals and delimited identifiers count exactly.
func (b *builder) tokens(i, j int) []byte {
	h := sha256.New()
	for _, t := range b.toks[i:j] {
		text := t.Text
		switch t.Kind {
		case sqlsyntax.TokenEscape:
			// B'10' and X'10' are different values.
			text = strings.ToUpper(b.src.SQL[t.Start:t.Start+1]) + text
		case sqlsyntax.TokenWord, sqlsyntax.TokenVariable, sqlsyntax.TokenNumber:
			text = upperASCII(text)
		case sqlsyntax.TokenBad:
			text = b.src.SQL[t.Start:t.End]
		}
		for _, p := range []string{t.Kind, text} {
			h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(p))))
			h.Write([]byte(p))
		}
	}
	return h.Sum(nil)
}

func upperASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r - 'a' + 'A'
		}
		return r
	}, s)
}

// decide opens a decision. [base, baseEnd) holds the tokens that all its
// alternatives depend on, such as the operand of a simple CASE.
func (b *builder) decide(kind string, parent *arm, start, base, baseEnd int) *point {
	p := &point{kind: kind, parent: parent, start: start, end: start, key: sum([]byte(kind), b.tokens(base, baseEnd))}
	b.points = append(b.points, p)
	return p
}

// add appends an alternative that is reached when [cond, condEnd) holds and no
// earlier condition did. Its key covers those earlier conditions too.
func (b *builder) add(p *point, role string, cond, condEnd int) *arm {
	if cond < condEnd {
		p.key = sum(p.key[:], b.tokens(cond, condEnd))
	}
	a := &arm{point: p, role: role, start: cond, end: condEnd, key: sum(p.key[:], []byte(role))}
	p.arms = append(p.arms, a)
	return a
}

func (b *builder) addImplicit(p *point, role string) {
	b.add(p, role, 0, 0).implicit = true
}

// assign gives every branch an id from its enclosing branch and the conditions
// that lead to it. Position only matters between decisions that are otherwise
// identical, so an edit elsewhere can never move an id to another branch.
func (b *builder) assign() {
	depth := map[*arm]int{}
	var levels [][]*arm
	slices.SortStableFunc(b.points, func(x, y *point) int { return cmp.Compare(x.start, y.start) })
	for _, p := range b.points {
		for _, a := range p.arms {
			n := 0
			if o := a.outer(); o != nil {
				n = depth[o] + 1
			}
			depth[a] = n
			if n == len(levels) {
				levels = append(levels, nil)
			}
			levels[n] = append(levels[n], a)
		}
	}
	for _, level := range levels {
		for _, a := range level {
			var parent string
			if o := a.outer(); o != nil {
				parent = o.id
			}
			a.key = sum([]byte{BranchIDVersion}, []byte(parent), a.key[:])
			a.name()
		}
		// A repeated decision also needs its full text, and then a count.
		level = slices.DeleteFunc(level, func(a *arm) bool { return a.context || a.skip })
		for _, same := range repeated(level) {
			for _, a := range same {
				a.key = sum(a.key[:], b.tokens(a.point.start, a.point.end))
				a.name()
			}
			for _, same := range repeated(same) {
				for i, a := range same {
					a.key = sum(a.key[:], binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, uint32(i)), uint32(len(same))))
					a.name()
				}
			}
		}
	}
	for _, p := range b.points {
		for _, a := range p.arms {
			if a.context || a.skip {
				continue
			}
			start, end := a.start, a.end
			if a.implicit {
				start, end = p.start, p.end
			}
			var parent string
			if p.parent != nil {
				parent = p.parent.branch()
			}
			b.out.Branches = append(b.out.Branches, Branch{a.id, p.kind, a.role, a.implicit, parent, a.conditions, b.at(start, end)})
		}
	}
}

func (a *arm) name() { a.id = a.point.kind + "." + a.role + "." + hex.EncodeToString(a.key[:8]) }

// repeated returns the groups of two or more equal keys, in source order.
func repeated(arms []*arm) (groups [][]*arm) {
	arms = slices.Clone(arms)
	slices.SortStableFunc(arms, func(x, y *arm) int { return bytes.Compare(x.key[:], y.key[:]) })
	for i := 0; i < len(arms); {
		j := i + 1
		for j < len(arms) && arms[j].key == arms[i].key {
			j++
		}
		if j > i+1 {
			groups = append(groups, arms[i:j])
		}
		i = j
	}
	return groups
}
