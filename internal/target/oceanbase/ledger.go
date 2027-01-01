//go:build oceanbase

package oceanbase

import (
	"context"
	"database/sql"
	"errors"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/receipts"
)

func (m *migration) book() receipts.Tables {
	return receipts.Tables{Select: strong, Chunks: m.table(chunks), Generations: m.table(generations), Publications: m.table(publications)}
}

func (m *migration) InspectLoad(ctx context.Context, _ string, b *load.Binding, p plan.Plan, sealed capture.Manifest, freeze func() error) (load.Ledger, error) {
	var empty load.Ledger
	if err := m.Check(ctx); err != nil {
		return empty, err
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	_, status, err := m.bound(ctx, tx, *b, p, sealed)
	if err != nil {
		return empty, err
	}
	if status != "PREPARING" && status != "LOADING" && status != "DATA_LOADED" {
		return empty, artifact.ErrInvalid
	}
	ledger, _, err := m.book().Check(ctx, tx, *b, p, sealed, status)
	if err != nil {
		return empty, err
	}
	if err := freeze(); err != nil {
		return empty, err
	}
	if status == "PREPARING" {
		if err := m.barrier(ctx, tx); err != nil {
			return empty, err
		}
		for _, o := range p.Tables() {
			if err := checkEmpty(ctx, tx, o); err != nil {
				return empty, err
			}
		}
		if err := m.change(ctx, tx, *b, status, "LOADING"); err != nil {
			return empty, err
		}
		ledger.Status = "LOADING"
	}
	if err := m.commit(tx); err != nil {
		return empty, err
	}
	m.binding, m.plan, m.sealed = *b, p, sealed
	return ledger, nil
}

func (m *migration) CompleteTable(ctx context.Context, g load.Generation, t capture.Table) error {
	beforeTableReceipt()
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := m.barrier(ctx, tx); err != nil {
		return err
	}
	b := m.binding
	_, status, err := m.bound(ctx, tx, b, m.plan, m.sealed)
	if err != nil || status != "LOADING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	digest, err := artifact.Hash(t)
	if err != nil {
		return err
	}
	err = one(ctx, tx, "INSERT INTO "+m.table(publications)+" VALUES (?,?,?,?,?,?,?)",
		t.ID, b.RunID, g.Number, g.PhysicalID, digest, len(t.Chunks), t.Rows)
	if err != nil {
		return err
	}
	// Validate the prospective publication, including empty tables, inside
	// its transaction. No local number of successful sends authorizes it.
	if _, _, err := m.book().Check(ctx, tx, b, m.plan, m.sealed, status); err != nil {
		return err
	}
	beforeTableCommit()
	return m.commit(tx)
}

func (m *migration) Loaded(ctx context.Context, tables, completed int, rows int64) error {
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := m.barrier(ctx, tx); err != nil {
		return err
	}
	b := m.binding
	_, status, err := m.bound(ctx, tx, b, m.plan, m.sealed)
	if err != nil || status != "LOADING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	ledger, total, err := m.book().Check(ctx, tx, b, m.plan, m.sealed, "DATA_LOADED")
	if err != nil || len(ledger.Published) != tables || len(ledger.Completed) != completed || total != rows {
		return errors.Join(target.ErrReceipt, err)
	}
	if err := m.completedDDL(ctx, tx, b); err != nil {
		return err
	}
	if err := m.change(ctx, tx, b, status, "DATA_LOADED"); err != nil {
		return err
	}
	return m.commit(tx)
}

// Status uses one read-only snapshot and never acquires a controller lock.
// Resume and verify additionally validate every descriptor against capture.
func (m *migration) Progress(ctx context.Context, _ string, b load.Binding) (load.Progress, error) {
	var p load.Progress
	if !m.accepts(b.Identity) {
		return p, artifact.ErrInvalid
	}
	tx, err := m.control.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	s, err := m.catalog(ctx, tx)
	if err != nil {
		return p, err
	}
	hash := s.controls()
	if !b.Preparing && hash != b.ControlHash {
		return p, artifact.ErrInvalid
	}
	p.Status, err = m.job(ctx, tx, b.Identity, hash)
	if err != nil {
		return p, err
	}
	if b.Preparing {
		if p.Status != "PREPARING" {
			return p, artifact.ErrInvalid
		}
		return p, nil
	}
	proofs, err := m.proofs(ctx, tx, b.RunID)
	if err != nil {
		return p, err
	}
	count := len(controls)
	type foreignKey struct {
		parent int64
		shape  string
	}
	foreign := map[string]foreignKey{}
	for _, r := range s {
		for name, line := range r.Foreign {
			if _, exists := foreign[name]; exists {
				return p, artifact.ErrInvalid
			}
			foreign[name] = foreignKey{r.OID, artifact.SHA256([]byte(line))}
		}
	}
	for _, entry := range proofs {
		if entry.state == "INTENT" {
			if p.Status != "LOADING" && p.Status != "PREPARING" {
				return p, artifact.ErrInvalid
			}
			delete(foreign, entry.name)
			continue
		}
		if fk, ok := foreign[entry.name]; ok {
			if fk.parent != entry.physical || fk.shape != entry.shape {
				return p, artifact.ErrInvalid
			}
			delete(foreign, entry.name)
		} else {
			r := s[entry.name]
			if r.OID != entry.physical || r.base() != entry.shape {
				return p, artifact.ErrInvalid
			}
			count++
		}
	}
	if count != len(s) || len(foreign) != 0 {
		return p, artifact.ErrInvalid
	}
	for _, g := range b.Tables {
		if r := proofs[g.TableID]; r.physical != g.PhysicalID || s[r.name].Kind != "TABLE" {
			return p, artifact.ErrInvalid
		}
	}
	return m.book().Progress(ctx, tx, b, p.Status)
}

func (*migration) BeginWhole(context.Context, string, plan.Plan, capture.Manifest, plan.Entry, load.Generation, func() error) (plan.Entry, load.Generation, error) {
	return plan.Entry{}, load.Generation{}, artifact.ErrInvalid
}
func (*migration) CompleteWhole(context.Context, load.Generation, capture.Table, load.Batches) error {
	return artifact.ErrInvalid
}
func (*migration) PublishWhole(context.Context, plan.Entry, load.Generation, capture.Table, load.Batches, func() error, func(plan.Entry) error) error {
	return artifact.ErrInvalid
}
