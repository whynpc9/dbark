package lint

import "strconv"

// Each clock read has a path of necessary conditions. It can be ruled out
// only when the call's actual arguments contradict one of those conditions.
type clockPaths struct {
	written map[string]bool
	reads   []*clockGuard
}

type clockGuard struct {
	parent *clockGuard
	depth  int
	name   string
	arg    int
	want   bool
	// A nil literal tests IS NULL. Otherwise compare exact integers.
	literal *int64
}

func (c *clockPaths) possible(g *clockGuard, args []any, omitted []bool) bool {
	for ; g != nil; g = g.parent {
		if c.written[g.name] || g.arg >= len(args) || g.arg >= len(omitted) || omitted[g.arg] {
			continue
		}
		arg := args[g.arg]
		equal := arg == nil
		if g.literal != nil {
			n, ok := arg.(int64)
			if !ok {
				continue
			}
			equal = n == *g.literal
		}
		if equal != g.want {
			return false
		}
	}
	return true
}

// dm8ClockFor runs only when the lexical check already found a clock.
// Keep that conservative answer if the parser cannot account for it.
func dm8ClockFor(in Input) func([]any, []bool) bool {
	c := &clockPaths{written: make(map[string]bool)}
	if len(dm8Parse(in, c)) != 0 || len(c.reads) == 0 {
		return func([]any, []bool) bool { return true }
	}
	return func(args []any, omitted []bool) bool {
		for _, path := range c.reads {
			if c.possible(path, args, omitted) {
				return true
			}
		}
		return false
	}
}

// clockBranches recognizes tests of an input against NULL or a single
// integer. Unknown conditions leave both arms possible. Never assume that
// the target takes the same branches the case declares for the source.
func (p *parser) clockBranches(cond []token) (yes, no *clockGuard) {
	outer := p.guard
	if p.clocks == nil || outer != nil && outer.depth >= maxNesting {
		return outer, outer
	}
	for len(cond) > 2 && cond[0].is("(") && cond[len(cond)-1].is(")") {
		cond = cond[1 : len(cond)-1]
	}
	if len(cond) < 3 || !p.isName(cond[0]) {
		return outer, outer
	}
	g := clockGuard{parent: outer, depth: 1, name: p.fold(cond[0])}
	if outer != nil {
		g.depth += outer.depth
	}
	switch {
	case len(cond) == 3 && cond[1].is("IS") && cond[2].is("NULL"):
		g.want = true
	case len(cond) == 4 && cond[1].is("IS") && cond[2].is("NOT") && cond[3].is("NULL"):
		g.want = false
	case len(cond) == 3 && cond[1].is("=", "<>", "!=") && cond[2].kind == number:
		n, err := strconv.ParseInt(cond[2].text, 10, 64)
		if err != nil {
			return outer, outer
		}
		g.literal, g.want = &n, cond[1].is("=")
	default:
		return outer, outer
	}
	for i, param := range p.in.Context.Target.Parameters {
		if param.Name == g.name {
			g.arg = i
			other := g
			other.want = !g.want
			return &g, &other
		}
	}
	return outer, outer
}
