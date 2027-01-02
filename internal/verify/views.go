package verify

import (
	"context"
	"os"
	"reflect"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/value"
)

// ViewShape is collected before and after the independent result comparison.
// A replacement with the same column names is still a different object.
type ViewShape struct {
	ID          string
	PhysicalID  int64
	Fingerprint string
	Matches     bool
}

type ViewResult struct {
	ID             string `json:"view_id"`
	Requested      string `json:"requested"`
	Grade          string `json:"grade"`
	OverrideSHA256 string `json:"override_sha256,omitempty"`
	SourceRows     *int64 `json:"source_rows,omitempty"`
	TargetRows     *int64 `json:"target_rows,omitempty"`
	Problem        string `json:"problem,omitempty"`
}

func (r *Report) checkViews(ctx context.Context, root *os.Root, src *capture.Reader, m capture.Manifest, dst Target, inventory Inventory, run load.Run) error {
	views := src.Plan.Views()
	if len(views) != len(inventory.Views) {
		return artifact.ErrInvalid
	}
	if len(views) == 0 {
		return nil
	}
	compare := src.Plan.Verification.Views != "compiled"
	if compare && len(m.Views) != len(views) {
		return artifact.ErrInvalid
	}
	valid := map[string]bool{}
	for id, physical := range inventory.Prerequisites {
		valid[id] = physical > 0
	}
	for i, o := range src.Plan.Tables() {
		t := inventory.Tables[i]
		valid[o.StableID] = t.Matches && t.PhysicalID == run.Tables[i].PhysicalID
	}
	for i, o := range views {
		s := inventory.Views[i]
		if s.ID != o.StableID {
			return artifact.ErrInvalid
		}
		result := ViewResult{ID: o.StableID, Requested: "compiled", Grade: "unverified", OverrideSHA256: o.Conversion.OverrideSHA256}
		if compare {
			result.Requested = "result_validated"
		}
		valid[s.ID] = inventory.ExactScope && s.Matches && s.PhysicalID > 0 && s.Fingerprint != ""
		for _, id := range o.Conversion.Dependencies {
			valid[s.ID] = valid[s.ID] && valid[id]
		}
		if !valid[s.ID] {
			r.Views.Compiled = "failed"
			result.Problem = "view_definition_or_dependency_mismatch"
		} else {
			result.Grade = "compiled"
			if compare {
				proof := m.Views[i]
				same, peak, err := src.CheckView(ctx, o, proof)
				r.PeakBytes = max(r.PeakBytes, peak)
				if err != nil {
					return err
				}
				enc, err := value.NewVersion(r.Encoding, o.StableID, src.Plan.Rules, o.Columns)
				if err != nil {
					return err
				}
				count, err := dst.Count(ctx, o)
				if err != nil {
					return err
				}
				observed, err := measureTarget(ctx, root, src.Limits, r.BucketBits, enc, count, func(visit func([]any) error) error {
					return dst.Scan(ctx, o, src.TargetRows(o, visit))
				}, nil)
				r.PeakBytes = max(r.PeakBytes, observed.Peak)
				if err != nil {
					return err
				}
				result.SourceRows, result.TargetRows = &proof.Rows, &observed.Scanned
				switch {
				case !same:
					result.Problem = "source_view_changed"
				case count != proof.Rows || observed.Scanned != count || observed.Digest != proof.Digest:
					result.Problem = "view_result_mismatch"
				default:
					result.Grade = "result_validated"
				}
			}
		}
		r.Views.Objects = append(r.Views.Objects, result)
		if result.Problem != "" {
			r.Unverified = append(r.Unverified, result.Problem+"_"+s.ID)
			if compare {
				r.Views.ResultValidated = "failed"
			}
		}
	}
	if r.Views.Compiled != "failed" {
		r.Views.Compiled = "passed"
	}
	if compare && r.Views.ResultValidated != "failed" {
		r.Views.ResultValidated = "passed"
	}
	return nil
}

// A replacement during the scan also invalidates the grades of views that
// read it transitively, even if their own definitions haven't changed.
func (r *Report) recheckViews(p plan.Plan, before, after Inventory) {
	if len(r.Views.Objects) == 0 {
		return
	}
	changed := map[string]bool{}
	for id, physical := range before.Prerequisites {
		changed[id] = after.Prerequisites[id] != physical
	}
	for i, o := range p.Tables() {
		changed[o.StableID] = i >= len(after.Tables) || !reflect.DeepEqual(before.Tables[i], after.Tables[i])
	}
	for i, o := range p.Views() {
		different := before.ExactScope != after.ExactScope || i >= len(after.Views) || before.Views[i] != after.Views[i]
		for _, id := range o.Conversion.Dependencies {
			different = different || changed[id]
		}
		if !different {
			continue
		}
		changed[o.StableID] = true
		result := &r.Views.Objects[i]
		result.Grade = "unverified"
		result.Problem = "target_view_or_dependency_changed"
		r.Views.Compiled = "failed"
		if r.Views.ResultValidated != "not_requested" {
			r.Views.ResultValidated = "failed"
		}
		r.Coverage.ExactTargetScope = false
		r.Unverified = append(r.Unverified, result.Problem+"_"+o.StableID)
	}
}
