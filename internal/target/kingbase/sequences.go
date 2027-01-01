//go:build kingbasees

package kingbase

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/verify"
)

// Verify the union of consumers, including NULL-only columns and empty
// tables. A shared sequence is never authorized by just one table's MAX.
func checkHighWater(ctx context.Context, q reader, tables map[string]plan.Entry, o plan.Entry, g capture.Continuation) (bool, error) {
	var high sql.NullInt64
	for _, b := range o.Counter.Bindings {
		t, ok := tables[b.TableID]
		if !ok {
			return false, artifact.ErrInvalid
		}
		i := slices.IndexFunc(t.Columns, func(c catalog.Column) bool { return c.Ordinal == b.Column })
		if i < 0 {
			return false, artifact.ErrInvalid
		}
		var value sql.NullInt64
		if err := q.QueryRowContext(ctx, "SELECT max("+catalog.QuotePostgres(t.Names.Columns[i].Name)+")::bigint FROM ONLY "+t.TargetName).Scan(&value); err != nil {
			return false, err
		}
		if value.Valid && (!high.Valid || value.Int64 > high.Int64) {
			high = value
		}
	}
	return !high.Valid && g.Maximum == nil || high.Valid && g.Maximum != nil && *g.Maximum == high.Int64 && high.Int64 < g.Next, nil
}

func (m *migration) verifySequences(ctx context.Context, q reader, p plan.Plan, sealed capture.Manifest, s schema) ([]verify.Generator, error) {
	tables := map[string]plan.Entry{}
	for _, t := range p.Tables() {
		tables[t.StableID] = t
	}
	var result []verify.Generator
	gens := p.Generators()
	if len(gens) != len(sealed.Generators) || len(gens) != len(sealed.Epoch.Positions) {
		return nil, artifact.ErrInvalid
	}
	for i, o := range gens {
		rel := s[o.PhysicalName()]
		g, pos := sealed.Generators[i], sealed.Epoch.Positions[i]
		if rel.Position == nil || rel.Sequence == nil || g.ID != o.StableID || pos.ID != g.ID {
			return nil, artifact.ErrInvalid
		}
		high, err := checkHighWater(ctx, q, tables, o, g)
		if err != nil {
			return nil, err
		}
		matches := !rel.Position.Called && rel.Position.Last == g.Next
		result = append(result, verify.Generator{ObjectID: g.ID, Kind: "sequence", TableID: o.Counter.TableID, Column: o.Counter.Column, SourceCalled: pos.Called, Usage: sealed.Epoch.Evidence.SequenceUsage[g.ID],
			PhysicalID: rel.OID, StructureMatches: true, StepConfirmed: matches, ContinuationMatches: matches, HighWaterMatches: high})
	}
	return result, nil
}

// setval survives a transaction rollback. The sealed continuation and the
// committed OID are the intent. Accept an exact readback on retry, change
// only the untouched start state, and never rewind an allocated sequence.
func (m *migration) FinalizeGenerators(ctx context.Context, p plan.Plan, sealed capture.Manifest, tables []load.Generation) error {
	b := m.binding
	if !plan.KingbaseStructure(p.Rules) || !slices.Equal(tables, b.Tables) {
		return artifact.ErrInvalid
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := m.barrier(ctx, tx); err != nil {
		return err
	}
	s, status, err := m.bound(ctx, tx, b, p, sealed)
	if err != nil || status != "LOADING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	if _, _, err = m.book().Check(ctx, tx, b, p, sealed, "DATA_LOADED"); err != nil {
		return err
	}
	checks, err := m.verifySequences(ctx, tx, p, sealed, s)
	if err != nil {
		return err
	}
	gens := p.Generators()
	for _, check := range checks {
		if !check.HighWaterMatches {
			return artifact.ErrInvalid
		}
	}
	for i, o := range gens {
		if checks[i].ContinuationMatches {
			continue
		}
		if err := m.owns(ctx, tx); err != nil {
			return err
		}
		next := sealed.Generators[i].Next
		var confirmed int64
		err := tx.QueryRowContext(ctx, "SELECT setval($1::oid::regclass,$2::bigint,false) FROM "+o.TargetName+
			" WHERE NOT is_called AND last_value=$3::bigint", checks[i].PhysicalID, next, o.Counter.Start).Scan(&confirmed)
		if err != nil || confirmed != next {
			return errors.Join(load.ErrUnknown, err)
		}
		sequenceCheckpoint()
	}
	after, hash, err := m.catalog(ctx, tx, b.Rules)
	if err != nil || hash != b.ControlHash || !after.positionsMatch(p, sealed) {
		return errors.Join(artifact.ErrInvalid, err)
	}
	return m.commit(tx)
}
