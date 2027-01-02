package difftest

import (
	"reflect"
	"slices"
)

// TriggerEvidence fixes the firing conditions and the exact table order
// used by every effect digest. A source function, if separate, has its
// own identity. A table or function name is insufficient.
type TriggerEvidence struct {
	TableID      string   `json:"table_id"`
	FunctionID   string   `json:"function_id,omitempty"`
	SettingsHash string   `json:"source_settings_hash"`
	Timing       string   `json:"timing"`
	Level        string   `json:"level"`
	Events       []string `json:"events"`
	Tables       []string `json:"tables"`
}

// StatementCount is issued only for a successful, equal case whose actual
// counts on both sides and every repeat matched the declared numbers.
type StatementCount struct {
	Event    string `json:"event"`
	Affected int64  `json:"affected"`
}

func (c *Contract) triggerEvidence() *TriggerEvidence {
	t := c.Trigger
	p := &TriggerEvidence{TableID: t.Parent.StableID, FunctionID: t.FunctionID, SettingsHash: t.SettingsHash, Timing: t.Timing, Level: t.Level, Events: slices.Clone(t.Events)}
	for _, table := range c.Tables {
		p.Tables = append(p.Tables, table.StableID)
	}
	return p
}

// Valid checks the route-independent portion of the firing evidence.
// The release adapter must also bind all identities to its own inventory.
func (p *TriggerEvidence) Valid() bool {
	if p == nil || p.TableID == "" || !isSHA256(p.SettingsHash) || len(p.Tables) == 0 || len(p.Events) == 0 ||
		!slices.Contains([]string{"row", "statement"}, p.Level) || !slices.Contains([]string{"before", "after", "instead_of"}, p.Timing) {
		return false
	}
	for i, op := range p.Events {
		if !slices.Contains([]string{"insert", "update", "delete"}, op) || slices.Contains(p.Events[:i], op) {
			return false
		}
	}
	for i, id := range p.Tables {
		if id == "" || slices.Contains(p.Tables[:i], id) {
			return false
		}
	}
	return true
}

// validTrigger checks the gate again on a persisted result. Even when
// private effects are withheld the only counts retained are numbers that
// the case had to declare and both adapters had to measure independently.
func (r Report) validTrigger() bool {
	p := r.Trigger
	if p == nil {
		for _, k := range r.Cases {
			if len(k.Executed) > 0 || slices.ContainsFunc(k.Source, triggerObservation) || slices.ContainsFunc(k.Target, triggerObservation) {
				return false
			}
		}
		return true
	}
	if !p.Valid() || r.SourceSide != SourceTwin || r.ReadonlyApproval != "" || !isSHA256(r.Twin) || !isSHA256(r.Sandbox) {
		return false
	}
	got := triggerCoverage{}
	for _, k := range r.Cases {
		if k.Verdict != Equal || len(k.Masked) > 0 || len(k.Source) != Repetitions || len(k.Target) != Repetitions || len(k.Executed) > maxStatements {
			return false
		}
		var counts []int64
		for _, s := range k.Executed {
			if !slices.Contains(p.Events, s.Event) || s.Affected < 0 || s.Affected > MaxRows {
				return false
			}
			counts = append(counts, s.Affected)
			got[s.Event] = max(got[s.Event], s.Affected)
		}
		first := k.Source[0]
		if !p.validObservation(first, counts, r.Withheld) {
			return false
		}
		for _, observations := range [][]Observed{k.Source[1:], k.Target} {
			for _, o := range observations {
				if !reflect.DeepEqual(o, first) {
					return false
				}
			}
		}
	}
	return len(got.reasons(&Trigger{Events: p.Events})) == 0
}

func (p *TriggerEvidence) validObservation(o Observed, counts []int64, withheld bool) bool {
	if o.Value != "" || o.ValueMAC != "" || o.Code != "" || o.Message != "" {
		return false
	}
	failed := len(counts) == 0
	if failed {
		if o.Kind != "error" || !slices.Contains([]string{Constraint, DivideZero, Conversion, Overflow, Truncation, Domain, Cardinality, NoData, UserRaised}, o.Category) {
			return false
		}
	} else if o.Kind != "trigger" || o.Category != "" {
		return false
	}
	if withheld {
		return o.Isolation == Reset && o.Effects == nil
	}
	e := o.Effects
	if o.Isolation != "" || e == nil || e.Isolation != Reset || len(e.Out)+len(e.Sets) != 0 || e.RowCount != nil ||
		e.DurableWrites || !slices.Equal(e.Initial, e.Durable) || len(e.Initial) != len(p.Tables) || len(e.Tables) != len(p.Tables) {
		return false
	}
	if failed {
		// The failing statement has no count. Earlier statements can
		// have effects visible until the outer rollback.
		if !slices.Contains([]string{Open, RolledBack, Doomed}, e.Transaction) || e.RolledBack != (e.Transaction == RolledBack) ||
			e.PartialWrites != !slices.Equal(e.Initial, e.Tables) || len(e.Affected) >= maxStatements ||
			slices.ContainsFunc(e.Affected, func(n int64) bool { return n < 0 || n > MaxRows }) {
			return false
		}
	} else if e.Transaction != Open || e.RolledBack || e.PartialWrites || !slices.Equal(e.Affected, counts) {
		return false
	}
	for i, d := range e.Initial {
		if !validDigest(d) || !validDigest(e.Tables[i]) || d.Schema != e.Tables[i].Schema {
			return false
		}
	}
	return true
}

func triggerObservation(o Observed) bool {
	return o.Kind == "trigger" || o.Effects != nil && len(o.Effects.Affected) > 0
}
