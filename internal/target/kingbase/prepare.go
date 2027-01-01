//go:build kingbasees

package kingbase

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
)

func one(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return errors.Join(target.ErrIncomplete, err)
	}
	return nil
}

func (m *migration) accepts(id load.Identity) bool {
	return id.DestinationID == m.ID() && (id.Rules == plan.KingbaseRules || m.typed && id.Rules == plan.KingbaseTypesRules || m.structured && id.Rules == plan.KingbaseStructureRules) && id.ProfileID == m.profileID && id.Strategy == "prepared_row"
}

func (m *migration) job(ctx context.Context, q reader, id load.Identity, hash string, s schema) (string, error) {
	if !m.accepts(id) {
		return "", artifact.ErrInvalid
	}
	want, err := artifact.Hash(id)
	if err != nil {
		return "", err
	}
	var run, owner, catalog, status string
	var count int
	var digest string
	final := "''"
	if id.Rules == plan.KingbaseStructureRules {
		final = "final_hash"
	}
	err = q.QueryRowContext(ctx, "SELECT run_id,identity_hash,catalog_hash,job_state,count(*) OVER (),"+final+" FROM "+m.table(jobs)).Scan(&run, &owner, &catalog, &status, &count, &digest)
	if err != nil || run != id.RunID || owner != want || catalog != hash || count != 1 || id.Rules == plan.KingbaseStructureRules && !s.validFinal(status, digest) {
		return "", errors.Join(artifact.ErrInvalid, err)
	}
	return status, nil
}

func (m *migration) change(ctx context.Context, tx *sql.Tx, b load.Binding, from, to string) error {
	if err := m.owns(ctx, tx); err != nil {
		return err
	}
	return one(tx.ExecContext(ctx, "UPDATE "+m.table(jobs)+
		" SET job_state=$1 WHERE run_id=$2 AND identity_hash=$3 AND catalog_hash=$4 AND job_state=$5",
		to, b.RunID, b.IdentityHash, b.ControlHash, from))
}

func (m *migration) commit(tx *sql.Tx) error {
	if err := m.control.clean(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return m.control.clean()
}

// All controls, application tables, DDL receipts and initial owner are
// committed together. A restart can see only an empty namespace or the
// complete PREPARING transaction belonging to this exact run.
func (m *migration) Prepare(ctx context.Context, _ string, id load.Identity, p plan.Plan, sealed capture.Manifest, freeze func() error) ([]load.Generation, string, error) {
	if !m.accepts(id) || id.PlanHash != p.PlanHash || len(sealed.Tables) != len(p.Tables()) {
		return nil, "", artifact.ErrInvalid
	}
	defs, err := m.definitions(p)
	if err != nil {
		return nil, "", err
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	if err := m.barrier(ctx, tx); err != nil {
		return nil, "", err
	}
	empty, err := m.empty(ctx, tx)
	if err != nil {
		return nil, "", err
	}
	if empty {
		for _, d := range defs {
			if err := freeze(); err != nil {
				return nil, "", err
			}
			if _, err := tx.ExecContext(ctx, d.DDL); err != nil {
				if d.Entry != nil && d.Entry.Kind == "view" {
					return nil, "", errors.Join(load.ErrViewPreflight, err)
				}
				return nil, "", err
			}
		}
		if p.Rules == plan.KingbaseStructureRules {
			if err := m.createMembers(ctx, tx, p, false, freeze); err != nil {
				return nil, "", err
			}
		}
	}
	s, hash, err := m.catalog(ctx, tx, id.Rules)
	if err != nil || !s.match(defs) {
		return nil, "", errors.Join(artifact.ErrInvalid, err)
	}
	gens := s.generations(p)
	if empty {
		if err := m.recordDDL(ctx, tx, id, sealed, s, hash, defs, gens); err != nil {
			return nil, "", err
		}
	}
	status, err := m.job(ctx, tx, id, hash, s)
	if err != nil || status != "PREPARING" {
		return nil, "", errors.Join(artifact.ErrInvalid, err)
	}
	if err := m.checkDDL(ctx, tx, id.RunID, sealed, s, defs, gens); err != nil {
		return nil, "", err
	}
	if err := freeze(); err != nil {
		return nil, "", err
	}
	if err := m.owns(ctx, tx); err != nil {
		return nil, "", err
	}
	if err := m.commit(tx); err != nil {
		return nil, "", err
	}
	preparationCheckpoint()
	return gens, hash, nil
}

func (m *migration) recordDDL(ctx context.Context, tx *sql.Tx, id load.Identity, sealed capture.Manifest, s schema, hash string, defs []definition, gens []load.Generation) error {
	owner, err := artifact.Hash(id)
	if err != nil {
		return err
	}
	extra := ""
	if id.Rules == plan.KingbaseStructureRules {
		extra = ",''"
	}
	if err := one(tx.ExecContext(ctx, "INSERT INTO "+m.table(jobs)+" VALUES ($1,$2,$3,'PREPARING'"+extra+")", id.RunID, owner, hash)); err != nil {
		return err
	}
	for _, d := range defs {
		if err := one(tx.ExecContext(ctx, "INSERT INTO "+m.table(steps)+" VALUES ($1,$2,$3,$4)", d.Name, id.RunID, s[d.Name].OID, artifact.SHA256([]byte(d.DDL)))); err != nil {
			return err
		}
	}
	for i, g := range gens {
		digest, err := artifact.Hash(sealed.Tables[i])
		if err != nil {
			return err
		}
		if err := one(tx.ExecContext(ctx, "INSERT INTO "+m.table(generations)+" VALUES ($1,$2,$3,$4,$5)", g.TableID, id.RunID, g.PhysicalID, g.Number, digest)); err != nil {
			return err
		}
	}
	return nil
}

// Status can check the committed object identities without a plan. When
// replaying or verifying, also require the hash of every approved step.
func (m *migration) checkSteps(ctx context.Context, q reader, run string, s schema, defs []definition) error {
	ddl := map[string]string{}
	for name := range s {
		ddl[name] = ""
	}
	for _, d := range defs {
		ddl[d.Name] = artifact.SHA256([]byte(d.DDL))
	}
	err := each(ctx, q, "SELECT object_name,run_id,physical_id,ddl_hash FROM "+m.table(steps), func(rows *sql.Rows) error {
		var name, id, digest string
		var oid int64
		if err := rows.Scan(&name, &id, &oid, &digest); err != nil {
			return err
		}
		want, ok := ddl[name]
		if !ok || id != run || oid <= 0 || oid != s[name].OID || len(digest) != 64 || defs != nil && want != digest {
			return artifact.ErrInvalid
		}
		delete(ddl, name)
		return nil
	})
	if err != nil || len(ddl) != 0 {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return nil
}

func (m *migration) checkDDL(ctx context.Context, q reader, run string, sealed capture.Manifest, s schema, defs []definition, gens []load.Generation) error {
	if len(gens) != len(sealed.Tables) {
		return artifact.ErrInvalid
	}
	if err := m.checkSteps(ctx, q, run, s, defs); err != nil {
		return err
	}
	tables := map[string]int{}
	for i, g := range gens {
		tables[g.TableID] = i
	}
	err := each(ctx, q, "SELECT table_id,run_id,physical_id,generation_no,table_hash FROM "+m.table(generations), func(rows *sql.Rows) error {
		var g load.Generation
		var id, digest string
		if err := rows.Scan(&g.TableID, &id, &g.PhysicalID, &g.Number, &digest); err != nil {
			return err
		}
		i, ok := tables[g.TableID]
		if !ok || id != run || g != gens[i] || g.TableID != sealed.Tables[i].ID {
			return artifact.ErrInvalid
		}
		want, err := artifact.Hash(sealed.Tables[i])
		if err != nil || digest != want {
			return artifact.ErrInvalid
		}
		delete(tables, g.TableID)
		return nil
	})
	if err != nil || len(tables) != 0 {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return nil
}

// Check both the original physical binding and the independently generated
// declarations. Neither a local cache nor a target table name proves identity.
func (m *migration) bound(ctx context.Context, q reader, b load.Binding, p plan.Plan, sealed capture.Manifest) (schema, string, error) {
	if !m.accepts(b.Identity) || b.Preparing || len(b.Retired) != 0 || p.PlanHash != b.PlanHash {
		return nil, "", artifact.ErrInvalid
	}
	s, hash, err := m.catalog(ctx, q, b.Rules)
	if err != nil {
		return nil, "", err
	}
	defs, err := m.definitions(p)
	if err != nil || hash != b.ControlHash || !s.match(defs) || !slices.Equal(b.Tables, s.generations(p)) {
		return nil, "", artifact.ErrInvalid
	}
	status, err := m.job(ctx, q, b.Identity, hash, s)
	if err != nil {
		return nil, "", err
	}
	if b.Rules == plan.KingbaseStructureRules && status == "LOADING" {
		for i, o := range p.Generators() {
			pos := s[o.PhysicalName()].Position
			if i >= len(sealed.Generators) || pos == nil || pos.Called || pos.Last != o.Counter.Start && pos.Last != sealed.Generators[i].Next {
				return nil, "", artifact.ErrInvalid
			}
		}
	}
	if b.Rules == plan.KingbaseStructureRules && status != "PREPARING" && status != "LOADING" && !s.finalized(p, sealed) {
		return nil, "", artifact.ErrInvalid
	}
	if err := m.checkDDL(ctx, q, b.RunID, sealed, s, defs, b.Tables); err != nil {
		return nil, "", err
	}
	return s, status, nil
}
