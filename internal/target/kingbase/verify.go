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
	"github.com/whynpc9/dbark/internal/value"
	"github.com/whynpc9/dbark/internal/verify"
)

func (m *migration) BeginVerification(ctx context.Context, b load.Binding) error {
	if !m.accepts(b.Identity) || b.Preparing {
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
	s, hash, err := m.catalog(ctx, tx, b.Rules)
	if err != nil || hash != b.ControlHash {
		return errors.Join(artifact.ErrInvalid, err)
	}
	status, err := m.job(ctx, tx, b.Identity, hash, s)
	if err != nil {
		return err
	}
	switch status {
	case "DATA_LOADED", "BLOCKED", "READY_FOR_CUTOVER", "VERIFYING":
	default:
		return artifact.ErrInvalid
	}
	if err := m.change(ctx, tx, b, status, "VERIFYING"); err != nil {
		return err
	}
	if err := m.commit(tx); err != nil {
		return err
	}
	m.binding = b
	return nil
}

func (m *migration) Inventory(ctx context.Context, run load.Run, p plan.Plan, sealed capture.Manifest) (verify.Inventory, error) {
	var result verify.Inventory
	b := m.binding
	if b.Identity != run.Identity || !slices.Equal(run.Tables, b.Tables) {
		return result, artifact.ErrInvalid
	}
	if err := m.Check(ctx); err != nil {
		return result, err
	}
	s, status, err := m.bound(ctx, m.control, b, p, sealed)
	if err != nil || status != "VERIFYING" {
		return result, errors.Join(artifact.ErrInvalid, err)
	}
	ledger, _, err := m.book().Check(ctx, m.control, b, p, sealed, status)
	if err != nil {
		return result, err
	}
	for _, o := range p.Tables() {
		actual := s[o.PhysicalName()]
		hash, err := artifact.Hash(actual)
		if err != nil {
			return result, err
		}
		result.Tables = append(result.Tables, verify.TargetShape{PhysicalID: actual.OID, Fingerprint: hash, Matches: true, Constraints: true, Receipts: ledger.Published[o.StableID]})
	}
	for _, o := range p.Views() {
		v := s[o.PhysicalName()]
		digest, err := artifact.Hash(v)
		if err != nil {
			return result, err
		}
		result.Views = append(result.Views, verify.ViewShape{ID: o.StableID, PhysicalID: v.OID, Fingerprint: digest, Matches: true})
	}
	if len(sealed.Generators) > 0 {
		result.Generators, err = m.verifySequences(ctx, m.control, p, sealed, s)
		if err != nil {
			return result, err
		}
	}
	result.ExactScope = true
	m.plan, m.sealed = p, sealed
	return result, m.control.clean()
}

func (m *migration) FinishVerification(ctx context.Context, to string) error {
	if to != "READY_FOR_CUTOVER" && to != "BLOCKED" {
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
	b := m.binding
	_, status, err := m.bound(ctx, tx, b, m.plan, m.sealed)
	if err != nil || status != "VERIFYING" {
		return errors.Join(artifact.ErrInvalid, err)
	}
	if _, _, err := m.book().Check(ctx, tx, b, m.plan, m.sealed, status); err != nil {
		return err
	}
	if err := m.change(ctx, tx, b, status, to); err != nil {
		return err
	}
	return m.commit(tx)
}

func (m *migration) Count(ctx context.Context, o plan.Entry) (int64, error) {
	s, err := m.fresh(ctx, m.address)
	if err != nil {
		return 0, err
	}
	defer s.Close()
	var n int64
	err = s.QueryRowContext(ctx, "SELECT count(*) FROM ONLY "+o.TargetName).Scan(&n)
	return n, errors.Join(err, s.clean())
}

func (m *migration) Scan(ctx context.Context, o plan.Entry, visit func([]any) error) error {
	return m.scan(ctx, o, false, visit)
}
func (m *migration) ScanByKey(ctx context.Context, o plan.Entry, visit func([]any) error) error {
	return m.scan(ctx, o, true, visit)
}

func (m *migration) scan(ctx context.Context, o plan.Entry, ordered bool, visit func([]any) error) error {
	s, err := m.fresh(ctx, m.address)
	if err != nil {
		return err
	}
	defer s.Close()
	obj := o.Physical()
	// The pinned Gokb driver reports a SQL NULL of text/varchar type as
	// an empty Go string, including the ::text projection of a numeric.
	// Use independent native null indicators in the same row. An empty
	// string alone is never evidence of NULL.
	stmt := plan.PostgresSelect(o.TargetName, obj.Columns, true)
	if ordered {
		if _, ok := o.OrderedIntegerKey(); !ok {
			return artifact.ErrInvalid
		}
		stmt += " ORDER BY d." + catalog.QuotePostgres(obj.PrimaryKey[0])
	}
	var nulls string
	fits := true
	args := make([]any, len(obj.Columns))
	if obj.Columns[0].Postgres != nil {
		args = append(args, &fits)
	}
	args = append(args, &nulls)
	err = each(ctx, s, stmt, func(rows *sql.Rows) error {
		row := make([]any, len(obj.Columns))
		for i := range row {
			args[i] = &row[i]
		}
		if err := rows.Scan(args...); err != nil {
			return err
		}
		if !fits || len(nulls) != len(row) {
			return value.ErrValue
		}
		for i, c := range obj.Columns {
			switch nulls[i] {
			case '1':
				row[i] = nil
			case '0':
				if row[i] == nil {
					return value.ErrValue
				}
				if c.Postgres != nil {
					v, err := value.PostgresWire(c, row[i])
					if o.Columns[i].Postgres == nil && (c.Type == "date" || c.Type == "timestamp" || c.Type == "time") {
						v, err = value.ParseCivil(c.Type, v)
					}
					if err != nil {
						return err
					}
					row[i] = v
				}
			default:
				return value.ErrValue
			}
		}
		return visit(row)
	})
	return errors.Join(err, s.clean())
}
