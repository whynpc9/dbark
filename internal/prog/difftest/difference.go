package difftest

import (
	"encoding/hex"
	"maps"
	"strconv"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/disposition"
)

// Review contains only operator decisions read from an owned file, alongside
// the agent proposal. A decision by itself can never turn a failure into a
// pass. An exact match must be measured again on both sides.
type Review struct {
	Proposal    disposition.Plan
	Decisions   disposition.File
	Basis       disposition.Basis
	ManualRisks []string
}

type Difference struct {
	Observation string `json:"observation"`
	Hash        string `json:"difference_hash"`
	ID          string `json:"id,omitempty"`
	Approval    string `json:"approval_hash,omitempty"`
}

func (c *Contract) consider(v *CaseResult, k Case, left, right []Outcome) {
	if c.Trigger != nil || c.Private || v.Verdict != Differ || len(k.Masked) > 0 || len(left) != Repetitions || len(right) != Repetitions {
		return
	}
	var observation string
	var a, b any
	switch v.Reason {
	case "value_differs", "null_differs":
		if c.Procedure != nil || !k.Observe[Return] {
			return
		}
		enc, err := c.Returns.encoder()
		if err != nil {
			return
		}
		hash := func(o Outcome) string {
			sum, err := enc.RowHash([]any{o.Results[0].Value})
			if err != nil {
				return ""
			}
			return hex.EncodeToString(sum[:])
		}
		x, y := hash(left[0]), hash(right[0])
		if x == "" || y == "" || x == y {
			return
		}
		observation, a, b = Return, x, y
	case "out_params_differ", "result_sets_differ":
		if c.Procedure == nil || left[0].Results[0].Failure != nil || right[0].Results[0].Failure != nil {
			return
		}
		x, ok := c.summary(k, left[0].Results[0])
		y, ok2 := c.summary(k, right[0].Results[0])
		if !ok || !ok2 || len(x.Out) != len(y.Out) || len(x.Sets) != len(y.Sets) {
			return
		}
		for i, v := range x.Out {
			if v != y.Out[i] {
				if observation != "" {
					return
				}
				observation = OutParams + "." + strconv.Itoa(i+1)
			}
		}
		for i, v := range x.Sets {
			if v != y.Sets[i] {
				if observation != "" || v.Count != y.Sets[i].Count || v.Schema != y.Sets[i].Schema {
					return
				}
				observation = ResultSets + "." + strconv.Itoa(i+1)
			}
		}
		if observation == "" {
			return
		}
		a, b = x, y
	default:
		// No exception for errors, timeouts, row counts, missing result sets,
		// changed schemas, table state, transactions or uncertain observations.
		return
	}
	hash, err := artifact.Hash(struct {
		Catalog                                            int
		Rules, StableID, Source, Target, Case, Observation string
		Left, Right                                        any
	}{disposition.CatalogVersion, Rules, c.StableID, c.Outline.SourceSHA256, c.TargetSHA256, k.Hash, observation, a, b})
	if err != nil {
		return
	}
	v.Difference = &Difference{Observation: observation, Hash: hash}
	d, declared := c.Review.Proposal.Difference(k.Name)
	if !declared || d.Hash != hash || d.Observation != observation {
		return
	}
	v.Difference.ID = d.ID
	basis := c.Review.Basis
	if basis.StableID != c.StableID || basis.Source != c.Outline.SourceSHA256 || basis.Target != c.TargetSHA256 ||
		basis.Rules != Rules || basis.Twin != c.Twin || basis.Sandbox != c.Sandbox {
		return
	}
	if approved, ok := c.Review.Decisions.Approved(basis, disposition.Behavior, k.Name, hash); ok {
		v.Verdict, v.Reason, v.Difference.Approval = EqualUnderApprovedDiff, "", approved
	}
}

// Verifiable is a prerequisite for the verified route. The release approval
// still has to bind this exact test result and verify its own credentials.
func (r Report) Verifiable() bool {
	if !r.Passed() || r.FormatVersion != ReportVersion || r.CatalogVersion != disposition.CatalogVersion || r.Rules != Rules ||
		len(r.PendingStrategies) > 0 || len(r.Cases) == 0 || len(r.Reasons) > 0 || len(r.Findings) > 0 ||
		r.Coverage.Basis != Declared || r.Coverage.SourceSHA256 != r.SourceSHA256 || r.Coverage.BranchIDVersion != branchVersion ||
		(r.Coverage.Status != "complete" && r.Coverage.Status != "waived") || len(r.Coverage.Uncovered) > 0 || !r.ValidHash() {
		return false
	}
	counts := map[string]int{}
	seen := map[string]bool{}
	for _, k := range r.Cases {
		if k.Name == "" || seen[k.Name] || !isSHA256(k.CaseSHA256) || k.Reason != "" ||
			len(k.Source) != Repetitions || len(k.Target) == 0 || len(k.Target)%Repetitions != 0 {
			return false
		}
		seen[k.Name] = true
		counts[string(k.Verdict)]++
		switch k.Verdict {
		case Equal:
			if k.Difference != nil {
				return false
			}
		case EqualUnderApprovedDiff:
			d := k.Difference
			if d == nil || d.ID == "" || !isSHA256(d.Approval) || !isSHA256(d.Hash) || d.Observation == "" || len(k.Masked) != 0 || r.Withheld {
				return false
			}
		default:
			return false
		}
	}
	for _, b := range r.Coverage.Branches {
		if len(b.Cases) == 0 && (b.Waived == "" || r.Coverage.Status != "waived") {
			return false
		}
	}
	for _, d := range r.Coverage.Defaults {
		if len(d.Cases) == 0 {
			return false
		}
	}
	return maps.Equal(r.Counts, counts) && r.validTrigger()
}

// Conditions binds the gate to current decisions, not a status copied from
// an earlier run. Pending manual risks cannot be hidden by editing a report.
func (r Report) Conditions(review Review) (disposition.Conditions, error) {
	b := review.Basis
	if !r.Verifiable() || r.StableID != b.StableID || r.SourceSHA256 != b.Source || r.TargetSHA256 != b.Target ||
		r.SuiteHash != b.Suite || r.Sandbox != b.Sandbox || r.Twin != b.Twin || b.Rules != r.Rules {
		return disposition.Conditions{}, artifact.ErrInvalid
	}
	// A production authorization covers exactly one pure function. It
	// never authorizes a behavior exception or manual testing strategy.
	if r.SourceSide == ProductionReadonly {
		if !r.Withheld || b.Twin != "" || b.Catalog != disposition.CatalogVersion || !review.Proposal.SQL() ||
			len(review.ManualRisks)+len(review.Proposal.Differences)+len(review.Proposal.Testing) != 0 {
			return disposition.Conditions{}, artifact.ErrInvalid
		}
		return disposition.Conditions{Catalog: b.Catalog, Mode: disposition.Tested, Decisions: []string{}, Differences: []string{}}, nil
	}
	if r.SourceSide != SourceTwin {
		return disposition.Conditions{}, artifact.ErrInvalid
	}
	accepted := 0
	for _, k := range r.Cases {
		if k.Verdict != EqualUnderApprovedDiff {
			continue
		}
		d, declared := review.Proposal.Difference(k.Name)
		sum, ok := review.Decisions.Approved(b, disposition.Behavior, k.Name, d.Hash)
		if !declared || !ok || d.Hash != k.Difference.Hash || d.ID != k.Difference.ID || d.Observation != k.Difference.Observation || sum != k.Difference.Approval {
			return disposition.Conditions{}, artifact.ErrInvalid
		}
		accepted++
	}
	if accepted != len(review.Proposal.Differences) {
		return disposition.Conditions{}, artifact.ErrInvalid
	}
	return review.Decisions.ForTest(b, review.Proposal, review.ManualRisks)
}
