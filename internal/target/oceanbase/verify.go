//go:build oceanbase

package oceanbase

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/spool"
	"github.com/whynpc9/dbark/internal/target/obdriver"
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
	s, err := m.catalog(ctx, tx)
	hash := s.controls()
	if err != nil || hash != b.ControlHash {
		return errors.Join(artifact.ErrInvalid, err)
	}
	status, err := m.job(ctx, tx, b.Identity, hash)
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
	result.ExactScope = true
	m.plan, m.sealed = p, sealed
	return result, m.Check(ctx)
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
	err = s.QueryRowContext(ctx, strong+"COUNT(*) FROM "+o.TargetName).Scan(&n)
	return n, errors.Join(err, obdriver.Warnings(ctx, s))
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
	var fields, lengths []string
	const fits = "__ob_dbark_fits"
	for _, c := range obj.Columns {
		col := quote(c.Name)
		if c.Postgres != nil && (c.Type == "text" || c.Type == "bytea" || c.Type == "character varying") {
			lengths = append(lengths, "COALESCE(OCTET_LENGTH("+col+"),0)")
			col = "CASE WHEN " + fits + " THEN " + col + " END"
		}
		fields = append(fields, col)
	}
	from := o.TargetName
	if len(lengths) > 0 {
		// Guard even a modified LONGTEXT/LONGBLOB on the server, before
		// the client allocates it. Never suppress an oversized row.
		from = "(SELECT d.*,(" + strings.Join(lengths, "+") + ")<=" + strconv.Itoa(spool.MaxFrame) + " AS " + fits + " FROM " + from + " d) bounded"
		fields = append(fields, fits)
	}
	query := strong + strings.Join(fields, ",") + " FROM " + from
	if ordered {
		if _, ok := o.OrderedIntegerKey(); !ok {
			return artifact.ErrInvalid
		}
		query += " ORDER BY " + quote(obj.PrimaryKey[0])
	}
	raw := make([][]byte, len(obj.Columns))
	args := make([]any, len(raw))
	for i := range raw {
		args[i] = &raw[i]
	}
	valid := true
	if len(lengths) > 0 {
		args = append(args, &valid)
	}
	err = each(ctx, s, query, func(rows *sql.Rows) error {
		if err := rows.Scan(args...); err != nil {
			return err
		}
		if !valid {
			return value.ErrValue
		}
		row := make([]any, len(raw))
		for i, c := range o.Columns {
			v, err := decode(c, raw[i])
			if err != nil {
				return err
			}
			row[i] = v
		}
		return visit(row)
	})
	if err != nil {
		return err
	}
	return obdriver.Warnings(ctx, s)
}

// parseTime=false and a text-protocol SELECT preserve fractional digits,
// zero-length bytes and NULL. Never route an exact decimal through float.
func decode(c catalog.Column, b []byte) (any, error) {
	if b == nil {
		return nil, nil
	}
	t, err := value.Describe(c)
	if err != nil {
		return nil, err
	}
	switch t.Kind {
	case "uint", "int":
		return strconv.ParseInt(string(b), 10, 64)
	case "bool":
		if len(b) != 1 || b[0] != '0' && b[0] != '1' {
			return nil, value.ErrValue
		}
		return b[0] == '1', nil
	case "uuid", "binary", "varbinary", "rowversion":
		return b, nil
	case "pg_timestamptz":
		return string(b) + "+00", nil
	case "date":
		return time.Parse(time.DateOnly, string(b))
	case "time":
		return time.Parse(time.TimeOnly, string(b))
	case "local_datetime":
		return time.Parse(time.DateTime, string(b))
	case "datetimeoffset":
		x, err := time.Parse(offsetLayout, string(b))
		if err != nil || x.Format(offsetLayout) != string(b) {
			return nil, value.ErrValue
		}
		return x, nil
	default:
		return string(b), nil
	}
}
