package difftest

import (
	"encoding/hex"
	"slices"
	"strings"
)

// A marker inserted by the caller is read before and after the caller's
// rollback. No procedure can name it. This distinguishes a no-op commit
// from a rollback even if every business row is unchanged.
const (
	Open       = "open"
	Committed  = "committed"
	RolledBack = "rolled_back"
	Doomed     = "uncommittable"
	Rebuild    = "rebuild"
	Reset      = "reset"
)

// Effects exist on the error path too. Only a normal return supplies the
// caller's output variables and row count. Each slice follows contract order.
type Effects struct {
	Out                    []any
	Sets                   []Set
	RowCount               *int64
	Affected               []int64 // direct count for each completed trigger DML
	Transaction            string
	Isolation              string
	Before, After, Durable []Digest
}

// Transaction classifies the actual fate of the caller's write. More than
// one marker or an impossible transition is not evidence.
func Transaction(before, after int64) (string, error) {
	switch {
	case before == 0 && after == 0:
		return RolledBack, nil
	case before == 1 && after == 0:
		return Open, nil
	case before == 1 && after == 1:
		return Committed, nil
	}
	return "", ErrObservation
}

type EffectSummary struct {
	Transaction   string   `json:"transaction"`
	Isolation     string   `json:"fixture_isolation"`
	RolledBack    bool     `json:"rolled_back"`
	PartialWrites bool     `json:"partial_writes"`
	DurableWrites bool     `json:"durable_writes"`
	Out           []string `json:"out_params,omitempty"`
	Sets          []Digest `json:"result_sets,omitempty"`
	Initial       []Digest `json:"initial_tables,omitempty"`
	Tables        []Digest `json:"tables,omitempty"`
	Durable       []Digest `json:"after_caller_rollback,omitempty"`
	RowCount      *int64   `json:"rowcount,omitempty"`
	Affected      []int64  `json:"affected,omitempty"`
}

func (c *Contract) outputs() []Field {
	var out []Field
	for _, f := range c.Parameters {
		if f.Output {
			out = append(out, f)
		}
	}
	return out
}

func validDigest(d Digest) bool {
	return isSHA256(d.Schema) && isSHA256(d.Hash) && d.Count >= 0 && d.Count <= MaxRows
}

func isSHA256(s string) bool {
	return len(s) == 64 && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) < 0
}

// summary checks completeness before comparing anything. An error does not
// excuse missing table or transaction evidence.
func (c *Contract) summary(k Case, r Result) (EffectSummary, bool) {
	var s EffectSummary
	e := r.Procedure
	if e == nil || r.Invalid || r.Timeout || (e.Isolation != Rebuild && e.Isolation != Reset) ||
		!slices.Contains([]string{Open, Committed, RolledBack, Doomed}, e.Transaction) {
		return s, false
	}
	if len(e.Before) != len(c.Tables) || len(e.After) != len(c.Tables) || len(e.Durable) != len(c.Tables) {
		return s, false
	}
	for i, b := range e.Before {
		a, d := e.After[i], e.Durable[i]
		if !validDigest(b) || !validDigest(a) || !validDigest(d) || a.Schema != b.Schema || d.Schema != b.Schema {
			return s, false
		}
	}
	s = EffectSummary{Transaction: e.Transaction, Isolation: e.Isolation, Initial: e.Before, Tables: e.After, Durable: e.Durable,
		RolledBack: e.Transaction == RolledBack, DurableWrites: !slices.Equal(e.Before, e.Durable)}
	s.PartialWrites = r.Failure != nil && (!slices.Equal(e.Before, e.After) || s.DurableWrites)
	if c.Trigger != nil {
		if len(e.Sets)+len(e.Out) != 0 || e.RowCount != nil || e.Isolation != Reset || e.Transaction == Committed || s.DurableWrites ||
			r.Failure == nil && e.Transaction != Open {
			return s, false
		}
		s.Affected = slices.Clone(e.Affected)
	} else if len(e.Affected) != 0 {
		return s, false
	}
	for i, set := range e.Sets {
		d := set.Ordered
		if i < len(k.Sets) && k.Sets[i] == Multiset {
			d = set.Multiset
		}
		if !validDigest(d) {
			return s, false
		}
		s.Sets = append(s.Sets, d)
	}
	if r.Failure != nil {
		return s, len(e.Out) == 0 && e.RowCount == nil
	}
	fields := c.outputs()
	if len(e.Out) != len(fields) {
		return s, false
	}
	if k.Observe[RowCount] && k.CountParam == "" {
		s.RowCount = e.RowCount
	}
	for i, f := range fields {
		enc, err := f.encoder()
		if err != nil {
			return s, false
		}
		h, err := enc.RowHash([]any{e.Out[i]})
		if err != nil {
			return s, false
		}
		s.Out = append(s.Out, hex.EncodeToString(h[:]))
		if k.CountParam != "" && f.Source == k.CountParam {
			n, ok := e.Out[i].(int64)
			if !ok {
				return s, false
			}
			s.RowCount = &n
		}
	}
	if k.Observe[RowCount] && (s.RowCount == nil || *s.RowCount < 0) {
		return s, false
	}
	return s, true
}
