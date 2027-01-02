// Package bundle describes approved, ordered program units without SQL.
package bundle

import (
	"errors"
	"slices"
)

var ErrDependency = errors.New("a required routine is absent, unapproved or cyclic")

// Schedule requires a closed, acyclic set. Stable IDs break ties within a wave.
func Schedule(graph map[string][]string) ([]string, error) {
	remaining := map[string]int{}
	calls := map[string][]string{}
	var ready, order []string
	for caller, needs := range graph {
		remaining[caller] = len(needs)
		if len(needs) == 0 {
			ready = append(ready, caller)
		}
		for _, id := range needs {
			calls[id] = append(calls[id], caller)
		}
	}
	for len(ready) > 0 {
		slices.Sort(ready)
		order = append(order, ready...)
		var next []string
		for _, id := range ready {
			for _, caller := range calls[id] {
				remaining[caller]--
				if remaining[caller] == 0 {
					next = append(next, caller)
				}
			}
		}
		ready = next
	}
	if len(order) != len(graph) {
		return nil, ErrDependency
	}
	return order, nil
}
