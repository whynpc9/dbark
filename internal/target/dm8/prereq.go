//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/review"
)

// Before DDL_STEPS exists the local bootstrap journal owns these intents.
// The complete prefix is imported atomically with the data DDL intents.
type prerequisiteJournal struct {
	Version int             `json:"format_version"`
	Steps   []functionProof `json:"steps"`
}

type functionProof struct {
	ID       string `json:"step_id"`
	Hash     string `json:"expected_hash"`
	State    string `json:"step_state"`
	Physical int64  `json:"physical_id"`
}

func newPrerequisiteJournal(steps []initialStep) *prerequisiteJournal {
	if len(steps) == 0 {
		return nil
	}
	j := &prerequisiteJournal{Version: 1}
	for _, s := range steps {
		j.Steps = append(j.Steps, functionProof{ID: s.id, Hash: s.hash, State: "PENDING"})
	}
	return j
}

func (j *prerequisiteJournal) valid(steps []initialStep, controlsStarted bool) bool {
	if j == nil {
		return len(steps) == 0
	}
	if len(j.Steps) != len(steps) || !j.validPrefix(controlsStarted) {
		return false
	}
	for i, p := range j.Steps {
		if p.ID != steps[i].id || p.Hash != steps[i].hash {
			return false
		}
	}
	return true
}

// The read-only progress command has the run identity but no decrypted
// plan. It must still reject an unknown version or incomplete prefix.
func (j *prerequisiteJournal) validPrefix(controlsStarted bool) bool {
	if j.Version != 1 || len(j.Steps) == 0 {
		return false
	}
	pending := false
	ids := make(map[string]bool, len(j.Steps))
	physical := make(map[int64]bool, len(j.Steps))
	for _, p := range j.Steps {
		if !review.Digest(p.ID) || !review.Digest(p.Hash) || ids[p.ID] || pending && p.State != "PENDING" {
			return false
		}
		ids[p.ID] = true
		switch p.State {
		case "EXPECTED":
			if p.Physical <= 0 || physical[p.Physical] {
				return false
			}
			physical[p.Physical] = true
		case "PENDING", "INTENT":
			if p.Physical != 0 || controlsStarted {
				return false
			}
			pending = true
		default:
			return false
		}
	}
	return true
}

func (m *migration) prerequisiteAccess(ctx context.Context, p plan.Plan) error {
	b := p.Prerequisites
	if b == nil {
		return nil
	}
	if m.programProfile == "" || m.programProfile != b.ProfileHash || p.Target.ProfileID != b.ProfileHash ||
		m.id.TargetIdentity != b.TargetIdentity || m.id.Namespace != b.Namespace ||
		p.Target.Namespace != b.Namespace || !p.Executable || p.Verification.Level != "full" {
		return artifact.ErrInvalid
	}
	if err := m.Check(ctx); err != nil {
		return err
	}
	return m.programAccess(ctx)
}

// The same step hashes are recomputed from the approved plan both for
// bootstrap and for independent verification of the persistent ledger.
func (m *migration) prerequisiteSteps(ctx context.Context, p plan.Plan) ([]initialStep, error) {
	if p.Prerequisites == nil {
		return nil, nil
	}
	if m.owner.PlanHash != p.PlanHash || m.owner.DestinationID != m.id || m.owner.ProfileID != p.Target.ProfileID {
		return nil, artifact.ErrInvalid
	}
	if err := m.prerequisiteAccess(ctx, p); err != nil {
		return nil, err
	}
	owner, err := artifact.Hash(m.owner)
	if err != nil {
		return nil, err
	}
	var steps []initialStep
	for _, id := range p.Prerequisites.DAG {
		u, ok := p.Prerequisites.Find(id)
		raw, mark, err := p.PrerequisiteStatement(id, owner)
		if !ok || err != nil {
			return nil, artifact.ErrInvalid
		}
		// Only the statement and catalog commitments are shared with the
		// after-full installer. The approval protocols are independent.
		unit := deploy.Unit{StableID: id, Conditions: u.Conditions, Name: u.Name, Kind: u.Kind, TargetSQLHash: u.TargetSQLHash, ReadbackHash: u.ReadbackHash}
		stmt, source, err := programSQL(unit, raw, mark)
		clear(raw)
		if err != nil {
			return nil, err
		}
		h, err := artifact.Hash([]string{"dbark/prereq/step/v1", owner, p.Prerequisites.Hash, id, source})
		if err != nil {
			return nil, err
		}
		d := creation{kind: "FUNCTION", name: u.Name, id: id, hash: h, create: stmt}
		steps = append(steps, initialStep{creation: d, function: &unit, sourceHash: source})
	}
	return steps, nil
}

func (m *migration) observePrerequisite(ctx context.Context, s initialStep, state string, physical int64) (int64, error) {
	step := programStep{state: state, physical: sql.NullInt64{Int64: physical, Valid: physical > 0}}
	id, err := m.observeRoutine(ctx, *s.function, step, s.sourceHash)
	if errors.Is(err, deploy.ErrConflict) {
		return 0, errors.Join(artifact.ErrInvalid, err)
	}
	return id, err
}

func (m *migration) installPrerequisites(ctx context.Context, steps []initialStep, j *bootstrapJournal, save, freeze func() error) error {
	if !j.Prerequisites.valid(steps, j.Confirmed != 0) {
		return artifact.ErrInvalid
	}
	if len(steps) == 0 {
		return nil
	}
	// Until all functions are confirmed, no control or business object
	// may have appeared. PENDING can never authorize adoption.
	if j.Prerequisites.Steps[len(steps)-1].State != "EXPECTED" {
		objects, err := m.namespaceObjects(ctx)
		if err != nil {
			return err
		}
		for i, s := range steps {
			if j.Prerequisites.Steps[i].State != "PENDING" {
				delete(objects, objectKey{"FUNCTION", s.name})
			}
		}
		if len(objects) != 0 {
			return artifact.ErrInvalid
		}
	}
	for i := range steps {
		s := &steps[i]
		proof := &j.Prerequisites.Steps[i]
		if err := freeze(); err != nil {
			return err
		}
		if err := m.Check(ctx); err != nil {
			return err
		}
		if err := m.programAccess(ctx); err != nil {
			return err
		}
		id, err := m.observePrerequisite(ctx, *s, proof.State, proof.Physical)
		if err != nil {
			return err
		}
		if proof.State == "PENDING" {
			proof.State = "INTENT"
			if err := save(); err != nil {
				return err
			}
		}
		if id == 0 {
			generationCheckpoint("before_prereq_create_" + s.id)
			if err := m.requireCreation(ctx, "PROCEDURE", deploy.ErrPrivilege); err != nil {
				return err
			}
			if err := freeze(); err != nil {
				return err
			}
			if err := m.Check(ctx); err != nil {
				return err
			}
			if err := m.programAccess(ctx); err != nil {
				return err
			}
			generationCheckpoint("before_prereq_send_" + s.id)
			_, execErr := m.control.ExecContext(ctx, s.create)
			generationCheckpoint("after_prereq_create_" + s.id)
			if err := m.Check(ctx); err != nil {
				return errors.Join(load.ErrUnknown, err)
			}
			id, err = m.observePrerequisite(ctx, *s, "INTENT", 0)
			if err != nil {
				return err
			}
			if id == 0 {
				return deploy.ErrAbsent
			}
			if execErr != nil {
				return load.ErrUnknown
			}
		}
		if proof.State != "EXPECTED" {
			proof.Physical, proof.State = id, "EXPECTED"
			if err := save(); err != nil {
				return err
			}
			generationCheckpoint("after_prereq_publish_" + s.id)
		}
		s.physical, s.published = id, true
	}
	return m.programAccess(ctx)
}
