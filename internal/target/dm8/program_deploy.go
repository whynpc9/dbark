//go:build dm8

package dm8

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

// BeginPrograms holds the original controller session across admission,
// creation, independent verification and report publication. A preparation
// file never authorizes resumption without its matching target ledger.
func (m *migration) BeginPrograms(ctx context.Context, b load.Binding, p plan.Plan, sealed capture.Manifest, proof *deploy.Proof, r *deploy.Request, admit func(*deploy.Proof) error) (*deploy.Proof, error) {
	if m.owner.RunID != "" || r.Plan.Validate(b, p) != nil {
		return nil, artifact.ErrInvalid
	}
	if err := m.Quiescent(ctx); err != nil {
		return nil, err
	}
	status, err := m.checkBinding(ctx, b)
	if err != nil {
		return nil, err
	}
	m.owner = b.Identity
	if status != "READY_FOR_CUTOVER" && (proof == nil || status != "VERIFYING" && status != "BLOCKED") {
		return nil, deploy.ErrNotReady
	}
	if err := m.checkWriters(ctx, m.control, p, b.Tables); err != nil {
		return nil, errors.Join(deploy.ErrNotReady, err)
	}
	if err := m.programAccess(ctx); err != nil {
		return nil, err
	}
	var rows int
	err = m.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM DDL_STEPS WHERE RUN_ID=? AND STEP_ID=?", m.owner.RunID, r.Plan.DAG[0]).Scan(&rows)
	if err != nil {
		return nil, err
	}
	if rows == 0 {
		if status != "READY_FOR_CUTOVER" {
			return nil, deploy.ErrNotReady
		}
		checked := map[string]bool{}
		for _, u := range r.Plan.Units {
			privilege := "PROCEDURE"
			if u.Kind == inventory.Trigger {
				privilege = "TRIGGER"
			}
			if !checked[privilege] {
				if err := m.requireCreation(ctx, privilege, deploy.ErrPrivilege); err != nil {
					return nil, err
				}
				checked[privilege] = true
			}
		}
		if err := m.absentPrograms(ctx, r.Plan); err != nil {
			return nil, err
		}
		if _, err := m.inspectLedger(ctx, "DATA_LOADED", b, p, sealed); err != nil {
			return nil, err
		}
		if proof == nil {
			proof = &deploy.Proof{FormatVersion: deploy.ProofVersion, IdentityHash: b.IdentityHash, Plan: r.Plan, Statements: map[string]deploy.Statement{}}
			for _, u := range r.Plan.Units {
				raw, err := r.Load(u)
				if err != nil {
					return nil, err
				}
				mark := artifact.SHA256([]byte(rand.Text()))
				_, hash, err := programSQL(u, raw, mark)
				if err != nil {
					return nil, err
				}
				proof.Statements[u.StableID] = deploy.Statement{Mark: mark, SourceHash: hash}
			}
		}
		if err := admit(proof); err != nil {
			return nil, err
		}
		generationCheckpoint("before_prog_pending")
		if err := m.reservePrograms(ctx, proof); err != nil {
			return nil, err
		}
		generationCheckpoint("after_prog_pending")
		m.installing = true
	} else {
		if rows != 1 || proof == nil || proof.Plan.Hash != r.Plan.Hash {
			return nil, artifact.ErrInvalid
		}
		m.programs = proof
		m.installing = status == "VERIFYING"
		if status != "VERIFYING" {
			// Never let an incomplete ledger authorize another CREATE
			// after installation was reported as complete.
			if err := m.requireProgramSteps(ctx); err != nil {
				return nil, err
			}
			if err := m.setVerificationState(ctx, status, "VERIFYING"); err != nil {
				return nil, err
			}
		}
	}
	m.programs = proof
	return proof, nil
}

// Revoke READY and reserve every step together. No routine can be sent
// before this transaction commits, even if its COMMIT reply is lost.
func (m *migration) reservePrograms(ctx context.Context, p *deploy.Proof) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	if err := m.programAccess(ctx); err != nil {
		return err
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := exactlyOne(tx.ExecContext(ctx, "UPDATE MIGRATION_JOBS SET JOB_STATE='VERIFYING' WHERE JOB_STATE='READY_FOR_CUTOVER' AND "+ownerWhere, ownerArgs(m.owner)...)); err != nil {
		return errors.Join(deploy.ErrNotReady, err)
	}
	for _, id := range p.Plan.DAG {
		hash, err := p.StepHash(id)
		if err != nil {
			return err
		}
		if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO DDL_STEPS (RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE)
			VALUES (?,?,?,'PENDING')`, m.owner.RunID, id, hash)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return m.Check(ctx)
}

func (m *migration) programAccess(ctx context.Context) error {
	if err := privateAccess(ctx, m.control); err != nil {
		return errors.Join(deploy.ErrNotReady, err)
	}
	var owner, schema string
	var exposure int
	err := m.control.QueryRowContext(ctx, `SELECT USER,SYS_CONTEXT('USERENV','CURRENT_SCHEMA'),
		(SELECT COUNT(*) FROM USER_TAB_PRIVS WHERE OWNER=USER) +
		(SELECT COUNT(*) FROM ALL_TRIGGERS WHERE TABLE_OWNER=USER AND (OWNER IS NULL OR OWNER<>USER))
		FROM DUAL`).Scan(&owner, &schema, &exposure)
	if err != nil {
		return err
	}
	if owner != m.id.Namespace || schema != owner || exposure != 0 {
		return deploy.ErrNotReady
	}
	return nil
}

func (m *migration) programGuard(ctx context.Context) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	state, err := m.job(ctx, m.owner)
	if err != nil {
		return err
	}
	if state != "VERIFYING" {
		return deploy.ErrNotReady
	}
	return m.programAccess(ctx)
}

func (m *migration) InstallPrograms(ctx context.Context, b load.Binding, p plan.Plan, sealed capture.Manifest, r *deploy.Request, freeze func() error) error {
	if m.programs == nil || m.programs.Plan.Hash != r.Plan.Hash || m.owner != b.Identity {
		return artifact.ErrInvalid
	}
	// Both the target and the local reports are now non-ready. Recheck
	// the complete inventory before even the first intent. A replacement
	// after a previous success must leave that success revoked.
	if _, err := m.inspectLedger(ctx, "DATA_LOADED", b, p, sealed); err != nil {
		return err
	}
	for _, u := range r.Plan.Ordered() {
		if err := freeze(); err != nil {
			return err
		}
		id, err := m.installProgram(ctx, u, r, freeze)
		if err != nil {
			return err
		}
		if err := r.Observed(u, id); err != nil {
			return err
		}
	}
	m.installing = false
	generationCheckpoint("after_prog_install")
	if err := m.programGuard(ctx); err != nil {
		return err
	}
	return m.checkWriters(ctx, m.control, p, b.Tables)
}

// The intent is durable before DDL. On restart, an absent intent may be
// executed, a matching live intent may be published, and nothing else may
// be adopted or replaced. A missing EXPECTED object is always a conflict.
func (m *migration) installProgram(ctx context.Context, u deploy.Unit, r *deploy.Request, freeze func() error) (int64, error) {
	if err := m.programGuard(ctx); err != nil {
		return 0, err
	}
	step, err := m.programStep(ctx, u.StableID)
	if err != nil {
		return 0, err
	}
	id, err := m.observeProgram(ctx, u, step)
	if err != nil || step.state == "EXPECTED" {
		return id, err
	}
	if !m.installing {
		return 0, artifact.ErrInvalid
	}
	if step.state == "PENDING" {
		if err := m.publishProgram(ctx, u, step, nil); err != nil {
			return 0, err
		}
		step.state = "INTENT"
	}
	if id == 0 {
		generationCheckpoint("before_prog_create_" + u.StableID)
		raw, err := r.Load(u)
		if err != nil {
			return 0, err
		}
		s := m.programs.Statements[u.StableID]
		stmt, digest, err := programSQL(u, raw, s.Mark)
		if err != nil || s.SourceHash != digest {
			return 0, artifact.ErrInvalid
		}
		if err := freeze(); err != nil {
			return 0, err
		}
		if err := m.programGuard(ctx); err != nil {
			return 0, err
		}
		generationCheckpoint("before_prog_send_" + u.StableID)
		_, execErr := m.control.ExecContext(ctx, stmt)
		generationCheckpoint("after_prog_create_" + u.StableID)
		if err := m.programGuard(ctx); err != nil {
			return 0, errors.Join(load.ErrUnknown, err)
		}
		id, err = m.observeProgram(ctx, u, step)
		if err != nil {
			return 0, err
		}
		if id == 0 {
			return 0, errors.Join(deploy.ErrAbsent, execErr)
		}
		if execErr != nil {
			return 0, errors.Join(load.ErrUnknown, execErr)
		}
	}
	if err := m.publishProgram(ctx, u, step, id); err != nil {
		return 0, err
	}
	generationCheckpoint("after_prog_publish_" + u.StableID)
	return id, nil
}

func (m *migration) publishProgram(ctx context.Context, u deploy.Unit, s programStep, id any) error {
	if err := m.programGuard(ctx); err != nil {
		return err
	}
	next := "INTENT"
	if s.state == "INTENT" {
		next = "EXPECTED"
	}
	args := []any{next, id, m.owner.RunID, u.StableID, s.hash, s.state}
	err := exactlyOne(m.control.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE=?,PHYSICAL_ID=?
		WHERE RUN_ID=? AND STEP_ID=? AND EXPECTED_HASH=? AND STEP_STATE=? AND PHYSICAL_ID IS NULL
		AND EXISTS (SELECT 1 FROM MIGRATION_JOBS WHERE JOB_STATE='VERIFYING' AND `+ownerWhere+")", append(args, ownerArgs(m.owner)...)...))
	if err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}
