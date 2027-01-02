package difftest

import (
	"reflect"
	"slices"
	"strings"
)

// A repeat compares the chosen ordering, error category and all effects.
// Vendor codes and server prose are not a portable user-error identity.
func (c *Contract) stableProcedure(k Case, side string, list []Outcome) (EffectSummary, string) {
	var first EffectSummary
	var category string
	for i, o := range list {
		if len(o.Results) != 1 {
			return first, side + "_incomplete_observation"
		}
		r := o.Results[0]
		if r.Timeout {
			return first, side + "_timeout"
		}
		s, ok := c.summary(k, r)
		if !ok {
			return first, side + "_incomplete_observation"
		}
		if c.Trigger != nil {
			if why := checkAffected(k.DML, s.Affected, r.Failure != nil); why != "" {
				return first, side + "_" + why
			}
		}
		got := ""
		if r.Failure != nil {
			got = r.Failure.Category
			if got == Permission {
				return first, side + "_permission"
			}
			switch got {
			case Constraint, DivideZero, Conversion, Overflow, Truncation, Domain, Cardinality, NoData, UserRaised, OtherError:
			default:
				return first, side + "_incomplete_observation"
			}
		}
		if i == 0 {
			first, category = s, got
		} else if got != category || !reflect.DeepEqual(first, s) {
			return first, "undeclared_nondeterminism"
		}
	}
	return first, ""
}

func (c *Contract) procedureAlone(k Case, side string, list []Outcome) string {
	s, reason := c.stableProcedure(k, side, list)
	if reason != "" {
		return reason
	}
	if side == SourceOnly && c.clock(k) || side == TargetOnly && c.targetClock(k) {
		return "undeclared_nondeterminism"
	}
	if len(s.Sets) != len(k.Sets) {
		return "result_set_count_differs"
	}
	if f := list[0].Results[0].Failure; f != nil {
		if f.Category == OtherError {
			return "error_not_classified"
		}
		if f.Category == UserRaised && k.Message == "" {
			return "error_message_not_declared"
		}
		if k.Message != "" && (f.Category != UserRaised || slices.ContainsFunc(list, func(o Outcome) bool { return !strings.Contains(o.Results[0].Failure.Message, k.Message) })) {
			return "error_message_differs"
		}
	} else if k.Message != "" {
		return "error_not_raised"
	}
	return ""
}

func (c *Contract) judgeProcedure(k Case, left, right []Outcome) judgement {
	differ := func(why string) judgement { return judgement{Verdict: Differ, Reason: why} }
	skip := func(why string) judgement { return judgement{Verdict: NotComparable, Reason: why} }
	a, why := c.stableProcedure(k, SourceOnly, left)
	if why == "undeclared_nondeterminism" {
		return differ(why)
	}
	if why != "" {
		return skip(why)
	}
	b, why := c.stableProcedure(k, TargetOnly, right)
	if why != "" {
		return differ(why)
	}
	if c.clock(k) || c.targetClock(k) {
		return differ("undeclared_nondeterminism")
	}
	x, y := left[0].Results[0], right[0].Results[0]
	if !slices.Equal(a.Initial, b.Initial) {
		return skip("initial_table_state_differs")
	}
	switch {
	case x.Failure == nil && y.Failure != nil:
		return differ("target_raised_error")
	case x.Failure != nil && y.Failure == nil:
		return differ("target_raised_no_error")
	case x.Failure != nil:
		if j := c.failures(k, results(left), results(right)); j.Verdict != Equal {
			return j
		}
	case k.Message != "":
		return skip("error_not_raised")
	}
	// Compare the pre-cleanup state and the committed state independently:
	// the same final rows can hide a different fate of the caller's work.
	switch {
	case a.PartialWrites != b.PartialWrites || a.DurableWrites != b.DurableWrites && x.Failure != nil:
		return differ("partial_writes_differ")
	case a.Transaction != b.Transaction:
		return differ("transaction_differs")
	case !slices.Equal(a.Tables, b.Tables):
		return differ("table_state_differs")
	case !slices.Equal(a.Durable, b.Durable):
		return differ("durable_state_differs")
	case len(a.Sets) != len(b.Sets):
		return differ("result_set_count_differs")
	case len(a.Sets) != len(k.Sets):
		return skip("result_sets_not_declared")
	case !reflect.DeepEqual(a.RowCount, b.RowCount):
		return differ("rowcount_differs")
	case !slices.Equal(a.Out, b.Out):
		return differ("out_params_differ")
	case !slices.Equal(a.Sets, b.Sets):
		return differ("result_sets_differ")
	}
	return judgement{Verdict: Equal}
}
