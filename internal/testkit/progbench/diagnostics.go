package progbench

import (
	"slices"

	"github.com/whynpc9/dbark/internal/prog/difftest"
)

// Only the published CLI vocabulary can leave the judge. The ordinal is
// one-based in the participant's own suite, never in the private suite.
type CaseDiagnostic struct {
	Number int      `json:"case_number"`
	Reason string   `json:"reason"`
	Source []string `json:"source,omitempty"`
	Target []string `json:"target,omitempty"`
}

func publicDiagnostics(r *difftest.Report) []CaseDiagnostic {
	var out []CaseDiagnostic
	if r == nil {
		return nil
	}
	for i, k := range r.Cases {
		if k.Verdict == difftest.Equal || !code.MatchString(k.Reason) {
			continue
		}
		out = append(out, CaseDiagnostic{i + 1, k.Reason, events(k.Source), events(k.Target)})
	}
	return out
}

func events(observations []difftest.Observed) []string {
	var out []string
	for _, o := range observations {
		switch o.Category {
		case difftest.Constraint, difftest.DivideZero, difftest.Conversion, difftest.Overflow,
			difftest.Truncation, difftest.Domain, difftest.Cardinality, difftest.NoData,
			difftest.UserRaised, difftest.Permission, difftest.OtherError:
			out = append(out, o.Category)
		}
		if e := o.Effects; e != nil {
			switch e.Transaction {
			case difftest.Open, difftest.Committed, difftest.RolledBack, difftest.Doomed:
				out = append(out, e.Transaction)
			}
			if e.PartialWrites {
				out = append(out, "partial_writes")
			}
			if e.DurableWrites {
				out = append(out, "durable_writes")
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
