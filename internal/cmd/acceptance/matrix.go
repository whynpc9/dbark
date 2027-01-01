package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// A case may depend on several different seams. Each selector names a real
// Go test or subtest, including the package, never a success message in a log.
type scenario struct {
	ID    string   `json:"id"`
	Point string   `json:"exercise"`
	Tests []string `json:"tests,omitempty"`
}

type route struct {
	Source, Target, Tags string
	Env                  []string
	Pilot                string
	Cases                []scenario
}

var selector = regexp.MustCompile(`^[a-z0-9_/]+\.Test[A-Za-z0-9_]+(/[A-Za-z0-9_-]+)*$`)

func (r route) validate() error {
	remaining := map[string]bool{}
	for family, count := range map[string]int{"F": 12, "R-T": 19, "V": 15} {
		for i := 1; i <= count; i++ {
			remaining[fmt.Sprintf("%s%02d", family, i)] = true
		}
	}
	if !selector.MatchString(r.Pilot) || r.Source == "" || r.Target == "" {
		return fmt.Errorf("missing pilot or adapter")
	}
	for _, c := range r.Cases {
		pgOnly := c.ID == "F07" && r.Source == "sqlserver"
		if !remaining[c.ID] || c.Point == "" || (len(c.Tests) == 0) != pgOnly {
			return fmt.Errorf("invalid or duplicate case %s", c.ID)
		}
		for _, name := range c.Tests {
			if !selector.MatchString(name) {
				return fmt.Errorf("invalid test in %s", c.ID)
			}
		}
		delete(remaining, c.ID)
	}
	if len(remaining) > 0 {
		return fmt.Errorf("incomplete PRD §14 matrix")
	}
	return nil
}

func (r route) tests() []string {
	tests := []string{r.Pilot}
	for _, c := range r.Cases {
		tests = append(tests, c.Tests...)
	}
	// A subtest alone cannot establish that its parent completed its final
	// assertions. Run the entire parent once, even when several cases share it.
	for _, name := range tests {
		pkg, test, _ := strings.Cut(name, ".")
		if root, _, ok := strings.Cut(test, "/"); ok {
			tests = append(tests, pkg+"."+root)
		}
	}
	slices.Sort(tests)
	return slices.Compact(tests)
}
