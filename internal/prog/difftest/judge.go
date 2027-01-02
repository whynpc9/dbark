package difftest

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/value"
)

type Verdict string

// A confirmed, exactly scoped exception is a distinct passing verdict.
const (
	Equal                  Verdict = "equal"
	EqualUnderApprovedDiff Verdict = "equal_under_approved_diff"
	Differ                 Verdict = "differ"
	NotComparable          Verdict = "not_comparable"
)

// encoder compares through Canonical Value, like table verification does.
func (f Field) encoder() (value.Encoder, error) {
	c := f.Column
	c.Nullable = true
	return value.New("prog_value", Rules, []catalog.Column{c})
}

// same is false for a value that the comparison type cannot hold.
func (f Field) same(a, b any) bool {
	e, err := f.encoder()
	if err != nil {
		return false
	}
	d, err := e.Differences([]any{a}, []any{b})
	return err == nil && len(d) == 0
}

func (f Field) holds(v any) bool {
	t, err := f.domain()
	return err == nil && t.Check(v) == nil
}

// stored compares what a side read back with the literals of the case.
func (c *Contract) stored(k Case, o Outcome) bool {
	if len(o.Arguments) != len(c.Parameters) || len(o.Rows) != len(c.Tables) {
		return false
	}
	for i, f := range c.Parameters {
		if !k.Omitted[i] && !f.same(k.Arguments[i], o.Arguments[i]) {
			return false
		}
	}
	for i, t := range c.Tables {
		var columns []catalog.Column
		var at []int
		for j, f := range t.Columns {
			if !f.Computed && !f.RowVersion {
				columns, at = append(columns, f.Column), append(at, j)
			}
		}
		want, ok := digests(columns, at, k.Rows[i])
		got, ok2 := digests(columns, at, o.Rows[i])
		if !ok || !ok2 || !slices.Equal(want, got) {
			return false
		}
	}
	return true
}

// digests is an ordered multiset. Neither side promises a row order.
func digests(columns []catalog.Column, at []int, rows [][]any) ([]string, bool) {
	if len(rows) == 0 {
		return nil, true
	}
	e, err := value.New("prog_fixture", Rules, columns)
	if err != nil {
		return nil, false
	}
	var out []string
	for _, r := range rows {
		picked := make([]any, len(at))
		for i, j := range at {
			if j >= len(r) {
				return nil, false
			}
			picked[i] = r[j]
		}
		h, err := e.RowHash(picked)
		if err != nil {
			return nil, false
		}
		out = append(out, string(h[:]))
	}
	slices.Sort(out)
	return out, true
}

// alike compares two results of the same side. The vendor code counts here.
func (c *Contract) alike(a, b Result) bool {
	if a.Failure != nil || b.Failure != nil {
		return a.Failure != nil && b.Failure != nil && a.Failure.Category == b.Failure.Category && a.Failure.Code == b.Failure.Code
	}
	return a.Timeout == b.Timeout && a.Invalid == b.Invalid && (a.Timeout || a.Invalid || c.Returns.same(a.Value, b.Value))
}

// unusable says why the executions of one side show nothing about the function.
func (c *Contract) unusable(k Case, side string, list []Outcome) string {
	if len(list) < Repetitions {
		return "not_run"
	}
	for _, o := range list {
		if o.Setup != nil {
			return side + "_refused_fixture"
		}
		if !c.stored(k, o) {
			return side + "_changed_fixture"
		}
		if len(o.Results) == 0 || len(o.Results) != len(list[0].Results) {
			return "not_run"
		}
	}
	return ""
}

// changing compares each execution with the first one.
func (c *Contract) changing(list []Outcome) bool {
	for _, o := range list[1:] {
		for i, r := range o.Results {
			if !c.alike(r, list[0].Results[i]) {
				return true
			}
		}
	}
	return false
}

type judgement struct {
	Verdict Verdict
	Reason  string
	Masked  []string // observations that were not compared
}

// judge decides one case from two executions per side. clock says that the
// source reads a clock on the way this case claims to take. approved says
// that a person accepted the declared nondeterminism for this exact text.
func (c *Contract) judge(k Case, source, target []Outcome, clock, approved bool) judgement {
	differ := func(reason string) judgement { return judgement{Verdict: Differ, Reason: reason} }
	skip := func(reason string) judgement { return judgement{Verdict: NotComparable, Reason: reason} }
	if len(source) < 2 || len(target) < 2 {
		// A timeout ends the run early. What is known still counts.
		if r := first(source); r != nil && r.Timeout {
			return skip("source_timeout")
		}
		if r := first(target); r != nil && r.Timeout {
			return differ("target_timeout")
		}
		return skip("not_run")
	}
	for _, side := range []struct {
		name     string
		outcomes []Outcome
	}{{"source", source}, {"target", target}} {
		if reason := c.unusable(k, side.name, side.outcomes); reason != "" {
			return skip(reason)
		}
	}
	if c.Procedure != nil {
		return c.judgeProcedure(k, source, target)
	}
	left, right := results(source), results(target)
	for _, r := range left {
		switch {
		case r.Timeout:
			return skip("source_timeout")
		case r.Invalid || r.Failure == nil && !c.Returns.holds(r.Value):
			return skip("source_value_outside_contract")
		case r.Failure != nil && r.Failure.Category == Permission:
			return skip("source_permission")
		}
	}
	for _, r := range right {
		if r.Timeout {
			return differ("target_timeout")
		}
		if r.Invalid || r.Failure == nil && !c.Returns.holds(r.Value) {
			return differ("target_value_outside_contract")
		}
	}
	declared := k.Masked[Return] != ""
	moving := clock || c.changing(source)
	if (moving || c.changing(target) || c.targetClock(k)) && !declared {
		return differ("undeclared_nondeterminism")
	}
	if declared && !moving {
		// Masking a stable function would only hide a difference.
		return differ("nondeterminism_not_in_source")
	}
	a := left[0]
	for _, b := range right {
		if b.Failure != nil && a.Failure == nil {
			return differ("target_raised_error")
		}
		if b.Failure == nil && a.Failure != nil {
			return differ("target_raised_no_error")
		}
	}
	if a.Failure != nil {
		return c.failures(k, left, right)
	}
	if !k.Observe[Return] {
		return skip("return_not_observed")
	}
	if declared {
		for _, b := range append(slices.Clone(left), right...) {
			if b.Failure != nil {
				return differ("error_differs")
			}
			if (b.Value == nil) != (a.Value == nil) {
				return differ("null_differs")
			}
		}
		if !approved {
			return skip("nondeterminism_not_approved")
		}
		return judgement{Equal, "", []string{Return}}
	}
	ways := target[0].Results
	for _, b := range ways {
		if !c.alike(ways[0], b) {
			return differ("target_depends_on_call_context")
		}
	}
	for _, b := range right {
		if !c.Returns.same(a.Value, b.Value) {
			if a.Value == nil || b.Value == nil {
				return differ("null_differs")
			}
			return differ("value_differs")
		}
	}
	return judgement{Verdict: Equal}
}

// failures compares categories. Vendor codes cannot match, and the text of a
// user's own error only where the case names a fragment of it.
func (c *Contract) failures(k Case, left, right []Result) judgement {
	a := left[0].Failure
	all := append(slices.Clone(left), right...)
	for _, r := range all {
		if r.Failure == nil || r.Failure.Category != a.Category {
			return judgement{Verdict: Differ, Reason: "error_differs"}
		}
	}
	switch {
	case !k.Observe[Error]:
		return judgement{Verdict: NotComparable, Reason: "error_not_observed"}
	case a.Category == OtherError || a.Category == Permission:
		return judgement{Verdict: NotComparable, Reason: "error_not_classified"}
	case a.Category == UserRaised && k.Message == "":
		return judgement{Verdict: NotComparable, Reason: "error_message_not_declared"}
	case a.Category != UserRaised && k.Message != "":
		// The servers word their own errors differently.
		return judgement{Verdict: NotComparable, Reason: "error_message_not_comparable"}
	}
	if a.Category == UserRaised {
		for _, r := range all {
			if !strings.Contains(r.Failure.Message, k.Message) {
				return judgement{Verdict: Differ, Reason: "error_message_differs"}
			}
		}
	}
	return judgement{Verdict: Equal}
}

func results(list []Outcome) []Result {
	var out []Result
	for _, o := range list {
		out = append(out, o.Results...)
	}
	return out
}

func first(list []Outcome) *Result {
	for _, o := range list {
		for i := range o.Results {
			if o.Results[i].Timeout {
				return &o.Results[i]
			}
		}
	}
	return nil
}
