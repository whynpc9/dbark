package sqlprobe

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/whynpc9/dbark/internal/target"
)

type fixture struct {
	engine backend
	queries
	address                     string
	control                     *session
	test                        *programTest
	guarded                     bool
	lost                        atomic.Bool
	created                     []string
	ledger, data, locks, values string
}

// Try each lock in both directions before creating any objects. Hold both
// on the original connection through reconciliation and cleanup.
func (f *fixture) guard(ctx context.Context) error {
	peer, err := f.fresh(ctx, f.address)
	if err != nil {
		return err
	}
	defer peer.Close()
	for _, key := range []int{1, 2} {
		for _, step := range []struct {
			s    *session
			op   lockOp
			want bool
		}{
			{f.control, acquire, true}, {peer, acquire, false}, {f.control, release, true},
			{peer, acquire, true}, {f.control, acquire, false}, {peer, release, true}, {f.control, acquire, true},
		} {
			got, err := f.engine.guard(ctx, step.s, key, step.op)
			if err != nil || got != step.want {
				return errors.Join(err, errGuard)
			}
		}
	}
	f.guarded = true
	return f.owns(ctx)
}

func (f *fixture) owns(ctx context.Context) error {
	if !f.guarded || f.lost.Load() {
		return errGuard
	}
	for _, key := range []int{1, 2} {
		if ok, err := f.engine.guard(ctx, f.control, key, held); err != nil || !ok {
			f.lost.Store(true)
			return errors.Join(err, errGuard)
		}
	}
	return nil
}

// Release explicitly before returning. In particular an OBServer can
// process disconnect asynchronously, leaving session locks briefly held.
func (f *fixture) releaseGuards(ctx context.Context) error {
	if err := f.owns(ctx); err != nil {
		return err
	}
	for _, key := range []int{2, 1} {
		if ok, err := f.engine.guard(ctx, f.control, key, release); err != nil || !ok {
			f.lost.Store(true)
			return errors.Join(err, errGuard)
		}
	}
	f.guarded = false
	return nil
}

func (f *fixture) checkEmpty(ctx context.Context) error {
	var count int
	if err := f.control.QueryRowContext(ctx, f.empty).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return errSession
	}
	return nil
}

func (f *fixture) create(ctx context.Context, name, columns string) error {
	if err := f.owns(ctx); err != nil {
		return err
	}
	if _, err := f.control.ExecContext(ctx, "CREATE TABLE "+name+" ("+columns+")"); err != nil {
		return err
	}
	f.created = append(f.created, name)
	return nil
}

func (f *fixture) dropLast(ctx context.Context) error {
	if err := f.owns(ctx); err != nil {
		return err
	}
	i := len(f.created) - 1
	if _, err := f.control.ExecContext(ctx, "DROP TABLE "+f.created[i]); err != nil {
		return err
	}
	f.created = f.created[:i]
	return nil
}

func (f *fixture) cleanup(ctx context.Context) error {
	for len(f.created) > 0 {
		if err := f.dropLast(ctx); err != nil {
			return err
		}
	}
	if err := f.owns(ctx); err != nil {
		return err
	}
	return f.checkEmpty(ctx)
}

func (f *fixture) setup(ctx context.Context) error {
	prefix := "dbk_" + strings.ToLower(rand.Text()[:16])
	f.ledger, f.data, f.locks, f.values = prefix+"_l", prefix+"_d", prefix+"_r", prefix+"_v"
	for _, t := range []struct{ name, columns string }{
		{f.ledger, `chunk_id varchar(48) primary key,spec varchar(16) not null,claim_sid bigint not null,
			claim_xid bigint not null,qty bigint,checksum_hex varchar(64),finished int default 0 not null,final_sid bigint,final_xid bigint`},
		{f.data, `chunk_id varchar(48) not null,seq_no int not null,payload varchar(64) not null,
			w_sid bigint not null,w_xid bigint not null,primary key(chunk_id,seq_no)`},
		{f.locks, "id int primary key,marker int not null"},
		{f.values, "id int primary key,amount decimal(38,8),txt varchar(128),offset_minutes smallint," + f.queries.values},
	} {
		if err := f.create(ctx, t.name, t.columns); err != nil {
			return err
		}
	}
	r, err := f.control.ExecContext(ctx, "INSERT INTO "+f.locks+" VALUES (1,0),(2,0)")
	return affected(r, err, 2)
}

func affected(r sql.Result, err error, want int64) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != want {
		return target.ErrIncomplete
	}
	return nil
}

func (f *fixture) objectID(ctx context.Context, name string) (int64, error) {
	var id int64
	err := f.control.QueryRowContext(ctx, f.tableID, name).Scan(&id)
	return id, err
}

// A marker distinguishes an implicit commit from independently committed
// DDL. Verify the physical identifier and shape again after replacement.
func (f *fixture) ddl(ctx context.Context) (bool, error) {
	s, err := f.fresh(ctx, f.address)
	if err != nil {
		return false, err
	}
	defer s.Close()
	tx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, "INSERT INTO "+f.locks+" VALUES (3,1)")
	if err = affected(r, err, 1); err != nil {
		return false, err
	}
	name := f.locks + "_ddl"
	const shape = "id int primary key"
	if _, err = tx.ExecContext(ctx, "CREATE TABLE "+name+" ("+shape+")"); err != nil {
		return false, err
	}
	if err = tx.Rollback(); err != nil {
		return false, err
	}
	var marker int
	if err = f.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+f.locks+" WHERE id=3 AND marker=1").Scan(&marker); err != nil {
		return false, err
	}
	first, err := f.objectID(ctx, name)
	implicit := marker == 1 && err == nil
	switch {
	case implicit:
		f.created = append(f.created, name)
	case marker == 0 && errors.Is(err, sql.ErrNoRows):
		if err = f.create(ctx, name, shape); err != nil {
			return false, err
		}
		first, err = f.objectID(ctx, name)
	default:
		return false, errors.Join(errValue, err)
	}
	if err != nil || first <= 0 {
		return false, errors.Join(errValue, err)
	}
	if err = f.dropLast(ctx); err != nil {
		return false, err
	}
	if _, err = f.objectID(ctx, name); !errors.Is(err, sql.ErrNoRows) {
		return false, errors.Join(errValue, err)
	}
	if err = f.create(ctx, name, shape); err != nil {
		return false, err
	}
	next, err := f.objectID(ctx, name)
	if err != nil || next <= 0 || next == first {
		return false, errors.Join(errValue, err)
	}
	return implicit, f.dropLast(ctx)
}
