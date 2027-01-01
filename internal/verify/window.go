package verify

import (
	"cmp"
	"container/heap"
	"slices"
)

// Bound live row storage independently of row count. A full window retains
// the lexicographically smallest complete groups, evicting the greatest
// first. The exclusive upper bound can only shrink during the pass. Thus
// an evicted group never re-enters with part of its multiplicity missing.
const windowBytes = 2 << 20

type group struct {
	row            string
	bucket         *Difference
	source, target int64
}

type groups []*group

func (g groups) Len() int           { return len(g) }
func (g groups) Less(i, j int) bool { return g[i].row > g[j].row }
func (g groups) Swap(i, j int)      { g[i], g[j] = g[j], g[i] }
func (g *groups) Push(x any)        { *g = append(*g, x.(*group)) }
func (g *groups) Pop() any {
	last := len(*g) - 1
	x := (*g)[last]
	(*g)[last] = nil
	*g = (*g)[:last]
	return x
}

type window struct {
	lower, upper string
	used         int
	byRow        map[string]*group
	ordered      groups
}

func (w *window) add(data []byte, b *Difference, source bool) error {
	key := string(data)
	if key < w.lower || w.upper != "" && key >= w.upper {
		return nil
	}
	g := w.byRow[key]
	if g == nil {
		// Charge the group, map, heap and slice capacity as well as payload.
		const overhead = 256
		if len(key)+overhead > windowBytes {
			return ErrBudget
		}
		g = &group{row: key, bucket: b}
		w.byRow[key] = g
		heap.Push(&w.ordered, g)
		w.used += len(key) + overhead
		for w.used > windowBytes {
			drop := heap.Pop(&w.ordered).(*group)
			w.upper = drop.row
			delete(w.byRow, drop.row)
			w.used -= len(drop.row) + overhead
		}
	}
	if source {
		g.source++
	} else {
		g.target++
	}
	return nil
}

func (r *refinement) unordered(rescan func(source, destination func([]any) error) error) error {
	var lower string
	for {
		w := window{lower: lower, byRow: make(map[string]*group)}
		add := func(source bool) func([]any) error {
			return func(row []any) error {
				b, err := r.bucket(row)
				if err != nil || b == nil {
					return err
				}
				data, err := r.enc.Encode(row)
				if err != nil {
					return err
				}
				return w.add(data, b, source)
			}
		}
		if err := rescan(add(true), add(false)); err != nil {
			return err
		}
		slices.SortFunc(w.ordered, func(a, b *group) int { return cmp.Compare(a.row, b.row) })
		for _, g := range w.ordered {
			r.whole(g)
			if r.t.Truncated && r.groups >= maxGroups {
				return nil
			}
		}
		if w.upper == "" {
			return nil
		}
		if r.groups >= maxGroups {
			r.t.Truncated = true
			return nil
		}
		lower = w.upper
	}
}
