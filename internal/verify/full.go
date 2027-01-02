package verify

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/operation"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/value"
)

// Target keeps the namespace lock through publication. The only target
// changes allowed through this interface are verification state transitions.
type Target interface {
	BeginVerification(context.Context, load.Binding) error
	Inventory(context.Context, load.Run, plan.Plan, capture.Manifest) (Inventory, error)
	Count(context.Context, plan.Entry) (int64, error)
	Scan(context.Context, plan.Entry, func([]any) error) error
	ScanByKey(context.Context, plan.Entry, func([]any) error) error
	FinishVerification(context.Context, string) error
	Close() error
}

type Options struct {
	DiagnosticValues bool
	Deployment       *deploy.Request
}

func Execute(ctx context.Context, dir string, run load.Run, c config.Config, src *capture.Reader, m capture.Manifest, dst Target, opts Options) (Report, error) {
	if c.Verification != src.Plan.Verification {
		return Report{}, artifact.ErrInvalid
	}
	if err := validate(run, src.Plan, m); err != nil {
		return Report{}, err
	}
	binding, err := load.ReadBinding(dir)
	if err != nil || binding.Identity != run.Identity || !slices.Equal(binding.Tables, run.Tables) {
		return Report{}, artifact.ErrInvalid
	}
	if err := src.CheckInput(m, dir); err != nil {
		return Report{}, err
	}
	if err := src.TrackSource(dir); err != nil {
		return Report{}, err
	}
	root, err := multiset.OpenSpool(c.Security.SpoolDir)
	if err != nil {
		return Report{}, err
	}
	defer root.Close()
	path := filepath.Join(dir, "verify.json")
	// A new attempt may replace its own status, never unrelated files.
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		old, err := artifact.ReadPrivate(dir, "verify.json", 64<<20)
		var prior Report
		if err != nil || artifact.Decode(old, &prior) != nil || !prior.compatibleWith(src.Plan) ||
			prior.RunID != run.RunID || prior.IdentityHash != run.IdentityHash {
			return Report{}, artifact.ErrInvalid
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, detailsFile)); !errors.Is(err, os.ErrNotExist) {
		if _, err := ReadDetails(dir, c.Security.EncryptionKeyEnv, run); err != nil {
			return Report{}, artifact.ErrInvalid
		}
	}
	proof, err := begin(ctx, dir, c.Security.EncryptionKeyEnv, run, binding, src.Plan, m, dst, opts.Deployment)
	if err != nil {
		return Report{}, err
	}
	report := newReport(run, src.Plan, m)
	if proof != nil {
		report.Programmability = proof.Plan.Checklist(false)
	}
	// Re-verification must revoke any previous approval before reading.
	// A crash can leave VERIFYING, which always requires a new full scan.
	if err := run.VerificationState(dir, "VERIFYING"); err != nil {
		return Report{}, err
	}
	if err := report.publish(dir, c.Security.EncryptionKeyEnv); err != nil {
		return Report{}, err
	}
	if opts.Deployment != nil {
		if err := opts.Deployment.Started(); err != nil {
			return report, err
		}
		if err := dst.(programTarget).InstallPrograms(ctx, binding, src.Plan, m, opts.Deployment, func() error { return src.CheckSource(ctx) }); err != nil {
			report.Unverified = append(report.Unverified, "program_deployment_incomplete")
			return report, errors.Join(err, report.publish(dir, c.Security.EncryptionKeyEnv))
		}
	}
	key, err := artifact.Secret(c.Security.EncryptionKeyEnv, "report", run.RunID)
	if err != nil {
		return report, err
	}
	defer clear(key)
	diag := &diagnostics{key: key, authorized: opts.DiagnosticValues}
	checkErr := report.check(ctx, root, run, c, src, m, dst, diag)
	switch {
	case errors.Is(checkErr, source.ErrWarning), errors.Is(checkErr, target.ErrIncomplete):
		report.Unverified = append(report.Unverified, "database_warning_or_incomplete_read")
		checkErr = errors.Join(ErrMismatch, checkErr)
	case errors.Is(checkErr, ErrBudget):
		report.Unverified = append(report.Unverified, "verification_budget_exceeded")
	case errors.Is(checkErr, value.ErrValue), errors.Is(checkErr, capture.ErrValue):
		report.Unverified = append(report.Unverified, "invalid_comparison_value")
	case checkErr != nil:
		report.Unverified = append(report.Unverified, "verification_interrupted")
		return report, errors.Join(checkErr, report.publish(dir, c.Security.EncryptionKeyEnv))
	}
	status := "BLOCKED"
	if checkErr == nil && report.Coverage.ExactTargetScope && report.Coverage.Matched == report.Coverage.Approved &&
		report.Constraints == "validated" && len(report.Unverified) == 0 {
		switch report.Level {
		case "full":
			status = "READY_FOR_CUTOVER"
		case "sampled":
			status = "SAMPLED"
			report.Unverified = append(report.Unverified, "full_content_not_compared")
		}
	}
	if err := src.CheckSource(ctx); err != nil {
		return report, err
	}
	if opts.Deployment != nil {
		if err := opts.Deployment.Check(); err != nil {
			return report, err
		}
	}
	if proof != nil {
		current, err := deploy.Read(dir, c.Security.EncryptionKeyEnv, binding, src.Plan)
		if err != nil || !reflect.DeepEqual(current, proof) {
			return report, artifact.ErrInvalid
		}
	}
	if err := dst.FinishVerification(ctx, status); err != nil {
		return report, err
	}
	report.Status = status
	report.ReadyForCutover = status == "READY_FOR_CUTOVER"
	report.ScopeComplete = report.ReadyForCutover
	report.Prerequisites = prerequisiteChecklist(src.Plan, report.ReadyForCutover)
	if proof != nil {
		report.Programmability = proof.Plan.Checklist(report.ReadyForCutover)
	}
	report.Conclusion = "failed"
	if status == "SAMPLED" {
		report.Conclusion = "sampled"
	}
	if report.ReadyForCutover {
		report.Conclusion = "passed"
		if len(report.LossReport) > 0 || len(report.StructureChanges) > 0 {
			report.Conclusion = "passed_with_approved_changes"
		}
	}
	if err := report.publish(dir, c.Security.EncryptionKeyEnv, diag.values...); err != nil {
		return Report{}, errors.Join(load.ErrUnknown, err)
	}
	if err := run.VerificationState(dir, status); err != nil {
		return Report{}, errors.Join(load.ErrUnknown, err)
	}
	if checkErr != nil {
		return report, checkErr
	}
	if status == "BLOCKED" {
		return report, ErrMismatch
	}
	return report, nil
}

func (r *Report) check(ctx context.Context, root *os.Root, run load.Run, c config.Config, src *capture.Reader, m capture.Manifest, dst Target, diag *diagnostics) error {
	before, err := dst.Inventory(ctx, run, src.Plan, m)
	if err != nil {
		return err
	}
	entries := src.Plan.Tables()
	if len(before.Tables) != len(entries) || !matchedPrerequisites(src.Plan, before) {
		return artifact.ErrInvalid
	}
	// Only independently inspected receipts from the bound generations
	// count toward committed progress. Ignore the local run cache.
	var confirmed int64
	for i, shape := range before.Tables {
		if shape.Receipts && shape.Matches && shape.PhysicalID == run.Tables[i].PhysicalID {
			confirmed += m.Tables[i].Rows
		}
	}
	operation.Confirmed(ctx, confirmed)
	r.Coverage.ExactTargetScope = before.ExactScope
	r.Constraints = "validated"
	r.Unverified = []string{}
	gens := src.Plan.Generators()
	if len(before.Generators) != len(gens) {
		return artifact.ErrInvalid
	}
	for i, o := range gens {
		g := before.Generators[i]
		if g.Kind != o.Counter.Kind || g.ObjectID != o.StableID || g.TableID != o.Counter.TableID || g.Column != o.Counter.Column {
			return artifact.ErrInvalid
		}
		r.Generators = append(r.Generators, g)
		status := &r.Identities
		if o.Kind == "sequence" {
			status = &r.Sequences
		}
		if !g.validated() {
			*status = "failed"
			r.Unverified = append(r.Unverified, "generator_mismatch_"+o.StableID)
		} else if *status != "failed" {
			*status = "validated"
		}
	}
	for i, o := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		enc, err := value.NewVersion(r.Encoding, o.StableID, src.Plan.Rules, o.Columns)
		if err != nil {
			return err
		}
		g, shape := run.Tables[i], before.Tables[i]
		t := Table{ID: o.StableID, Generation: g.Number, SchemaHash: hex.EncodeToString(enc.Schema[:]),
			TypeApprovalHash: o.TypeApprovalHash, BehaviorChanged: o.BehaviorChanged,
			SourceFingerprint: o.Fingerprint, TargetShape: shape, Differences: []Difference{}, Problems: []string{}}
		if !shape.Constraints {
			r.Constraints = "failed"
			t.Problems = append(t.Problems, "constraint_mismatch")
		}
		if !shape.Receipts {
			t.Problems = append(t.Problems, "transfer_incomplete")
		}
		if shape.PhysicalID != g.PhysicalID || !shape.Matches {
			t.Problems = append(t.Problems, "structure_or_generation_mismatch")
			r.Unverified = append(r.Unverified, o.StableID)
			r.Tables = append(r.Tables, t)
			continue
		}

		left, same, err := src.MeasureSource(ctx, root, enc, o, m.Tables[i])
		t.CaptureMatched = same
		r.PeakBytes = max(r.PeakBytes, left.Peak)
		if err != nil {
			return err
		}
		operation.Read(ctx, left.Scanned)
		targetCount, err := dst.Count(ctx, o)
		if err != nil {
			return err
		}
		var selection *sample
		if r.Level == "sampled" {
			if left.ExactCount == targetCount {
				s := selectSample(left)
				selection = &s
				t.Sample = &Sample{Method: "first_occupied_mod_16_v1"}
				left, t.Sample.SourceRows = s.project(left)
			} else {
				// Count already proves failure. Locate extra or missing rows
				// even if they fall entirely outside the rehearsal sample.
				t.Sample = &Sample{Method: "all_buckets_count_mismatch", SourceRows: left.Scanned}
			}
		}
		right, err := measureTarget(ctx, root, src.Limits, r.BucketBits, enc, targetCount, func(visit func([]any) error) error {
			return dst.Scan(ctx, o, src.TargetRows(o, visit))
		}, selection)
		r.PeakBytes = max(r.PeakBytes, right.Peak)
		if err != nil {
			return err
		}
		if t.Sample != nil {
			for _, b := range right.Buckets {
				t.Sample.TargetRows += b.Count
			}
		}
		t.compare(left, right)
		r.Coverage.Scanned++
		if len(t.Differences) != 0 {
			peak, err := diag.refine(ctx, root, src, dst, o, m.Tables[i], enc, &t, selection)
			r.PeakBytes = max(r.PeakBytes, peak)
			if err != nil {
				t.Problems = append(t.Problems, "diagnosis_incomplete")
				r.Tables = append(r.Tables, t)
				return err
			}
		}
		if len(t.Problems) == 0 {
			r.Coverage.Matched++
			verified := left.Scanned
			if t.Sample != nil {
				verified = t.Sample.SourceRows
			}
			operation.Verified(ctx, verified)
		}
		r.Tables = append(r.Tables, t)
	}
	if err := r.checkViews(ctx, root, src, m, dst, before, run); err != nil {
		return err
	}
	if err := src.Recheck(ctx, c); err != nil {
		return err
	}
	after, err := dst.Inventory(ctx, run, src.Plan, m)
	if err != nil {
		return err
	}
	r.recheckViews(src.Plan, before, after)
	if len(before.Views) != len(after.Views) {
		r.Coverage.ExactTargetScope = false
		r.Unverified = append(r.Unverified, "target_view_changed")
	}
	if !reflect.DeepEqual(before.Generators, after.Generators) {
		if r.Sequences != "not_applicable" {
			r.Sequences = "failed"
		}
		if r.Identities != "not_applicable" {
			r.Identities = "failed"
		}
		r.Unverified = append(r.Unverified, "target_generator_changed")
	}
	if !reflect.DeepEqual(before.Prerequisites, after.Prerequisites) || !reflect.DeepEqual(before.Tables, after.Tables) || before.ExactScope != after.ExactScope {
		r.Coverage.ExactTargetScope = false
		r.Unverified = append(r.Unverified, "target_catalog_changed")
	}
	return ctx.Err()
}
