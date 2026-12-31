package plan

import (
	"reflect"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
)

const (
	TruncateMicros = "time_truncate_microseconds_v1"
	OffsetToUTC    = "datetimeoffset_to_utc_v1"
)

// Transformation is the reviewer's contract. ApprovalHash is the required
// digest even in a draft. Only a matching request sets Approved.
type Transformation struct {
	Rule         string `json:"rule"`
	Impact       string `json:"impact"`
	LossType     string `json:"loss_type"`
	ApprovalRef  string `json:"approval_ref"`
	ApprovalHash string `json:"approval_hash"`
	Approved     bool   `json:"approved"`
}

type slot struct {
	table  string
	column int
}

func indexTransformations(in []config.Transformation) map[slot]config.Transformation {
	out := make(map[slot]config.Transformation, len(in))
	for _, r := range in {
		out[slot{r.TableID, r.Column}] = r
	}
	return out
}

func transformation(c catalog.Column, r config.Transformation) *Transformation {
	t := &Transformation{Rule: r.Rule, ApprovalRef: r.ApprovalRef}
	switch {
	case r.Rule == TruncateMicros && c.Type == "time" && c.Scale == 7:
		t.Impact = "discard the seventh fractional digit without rounding or carrying into the next second"
		t.LossType = "fractional_second_precision"
	case r.Rule == OffsetToUTC && c.Type == "datetimeoffset":
		t.Impact = "preserve the instant and fractional seconds, replace every original offset with UTC"
		t.LossType = "original_utc_offset"
	default:
		return nil
	}
	return t
}

// Consume requests by catalog ordinal, never by slice index or a display
// name. Any leftover request blocks the plan, including an obsolete approval.
func (o *Entry) bindTransformations(dst Target, requests map[slot]config.Transformation) (pending, invalid bool, err error) {
	for i, c := range o.Columns {
		k := slot{o.StableID, c.Ordinal}
		req, ok := requests[k]
		if !ok {
			continue
		}
		delete(requests, k)
		m := &o.Mappings[i]
		tr := transformation(c, req)
		if tr == nil || slices.Contains(o.PrimaryKey, c.Name) || m.Decision == Blocked || len(c.Features) != 0 {
			m.Decision, invalid = Blocked, true
			continue
		}
		// Independent of whether structural approval has already arrived.
		// Neither this digest nor the approved bit is its own input.
		tr.ApprovalHash, err = artifact.Hash(struct {
			Rules, Table, Structure, TargetName, Profile, Environment string
			Column                                                    catalog.Column
			TargetType                                                string
			Change                                                    Transformation
		}{TransformRules, o.StableID, o.Fingerprint, o.TargetName, dst.ProfileID, dst.EnvironmentFingerprint, c, m.Target, *tr})
		if err != nil {
			return false, false, err
		}
		m.Transform = tr
		tr.Approved = tr.ApprovalHash == req.ApprovalHash
		if tr.Approved {
			m.LossPolicy = "approved_transform"
		} else {
			m.LossPolicy, pending = "approval_required", true
			if m.Decision == Auto {
				m.Decision = OverrideRequired
			}
		}
	}
	return pending, invalid, nil
}

// Never trust a serialized Approved bit, even in a self-consistent plan.
// Capture also rebuilds the complete contract against the live catalog.
func (p Plan) validTransformations() bool {
	if p.Rules != TransformRules {
		for _, o := range p.Objects {
			for _, m := range o.Mappings {
				if m.Transform != nil || m.LossPolicy != "exact_only" {
					return false
				}
			}
		}
		return len(p.Policy.Transformations) == 0
	}
	policy := p.Policy
	policy.Transformations = slices.Clone(policy.Transformations)
	if len(policy.Transformations) == 0 || policy.NormalizeTransformations() != nil ||
		!slices.Equal(policy.Transformations, p.Policy.Transformations) {
		return false
	}
	if !p.Executable {
		return true
	}
	requests := indexTransformations(policy.Transformations)
	for _, o := range p.Tables() {
		check := Entry{Object: o.Object, TargetName: o.TargetName, Names: o.Names, Layout: o.Layout}
		if pending, err := check.mapTypes(p.Target, policy.TypeApprovals, p.Rules); err != nil || pending || check.TypeApprovalHash != o.TypeApprovalHash {
			return false
		}
		if pending, invalid, err := check.bindTransformations(p.Target, requests); err != nil || invalid || pending ||
			!reflect.DeepEqual(check.Mappings, o.Mappings) {
			return false
		}
	}
	return len(requests) == 0
}
