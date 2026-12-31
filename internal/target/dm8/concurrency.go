//go:build dm8

package dm8

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
)

func (f *fixture) reconnect(ctx context.Context) error {
	p, err := faultproxy.Start(ctx, f.endpoint.address)
	if err != nil {
		return err
	}
	defer p.Close()
	e := f.endpoint
	e.address = p.Address()
	pool := e.pool()
	defer pool.Close()
	c, _, err := f.pin(ctx, pool)
	if err != nil {
		return err
	}
	defer c.Close()
	p.Close()
	var v int
	if c.QueryRowContext(ctx, "SELECT 1 FROM DUAL").Scan(&v) == nil {
		return errSession
	}
	fresh, _, err := f.pin(ctx, f.db)
	if err != nil {
		return err
	}
	defer fresh.Close()
	return fresh.QueryRowContext(ctx, "SELECT 1 FROM DUAL").Scan(&v)
}

func (f *fixture) lockRow(ctx context.Context, id int) (*transaction, error) {
	s := store{fixture: f, writeDB: f.db}
	raw, err := s.Begin(ctx)
	if err != nil {
		return nil, err
	}
	t := raw.(*transaction)
	if err = t.update(ctx, id); err != nil {
		_ = t.Rollback()
		return nil, err
	}
	return t, nil
}

func (t *transaction) update(ctx context.Context, id int) error {
	return exactlyOne(t.tx.ExecContext(ctx, "UPDATE "+t.locks+" SET MARKER=MARKER+1 WHERE ID=?", id))
}

// No background user work participates. Only the two probe rows and the
// two pinned probe transactions are eligible for this cycle.
func (f *fixture) deadlock(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	a, err := f.lockRow(ctx, 1)
	if err != nil {
		return err
	}
	b, err := f.lockRow(ctx, 2)
	if err != nil {
		_ = a.Rollback()
		return err
	}
	type outcome struct{ update, rollback error }
	done := make(chan outcome, 2)
	compete := func(t *transaction, id int) {
		e := t.update(ctx, id)
		rb := t.Rollback()
		done <- outcome{e, rb}
	}
	go compete(a, 2)
	wait, stop := context.WithTimeout(ctx, 3*time.Second)
	err = f.wait(wait, b.sid, a.sid)
	stop()
	if err != nil {
		_ = b.Rollback()
		<-done
		return err
	}
	go compete(b, 1)
	first, second := <-done, <-done
	if first.update == nil {
		first, second = second, first
	}
	if first.rollback != nil || second.rollback != nil {
		return errors.Join(first.rollback, second.rollback)
	}
	if code(first.update) != -6403 || second.update != nil {
		return fmt.Errorf("deadlock outcomes: %v / %v", first.update, second.update)
	}
	return f.unchanged(ctx)
}

func (f *fixture) unchanged(ctx context.Context) error {
	var dirty int
	if err := f.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+f.locks+" WHERE ID IN (1,2) AND MARKER<>0").Scan(&dirty); err != nil {
		return err
	}
	if dirty != 0 {
		return errSession
	}
	return nil
}

var errInterrupt = errors.New("client or server remained active beyond grace period")

// One transaction owns row 1. A second holds row 2 and queues for row 1.
// Check for server-side termination while the first lock is STILL held.
func (f *fixture) interrupt(ctx context.Context, timeout bool) error {
	owner, err := f.lockRow(ctx, 1)
	if err != nil {
		return err
	}
	worker, err := f.lockRow(ctx, 2)
	if err != nil {
		_ = owner.Rollback()
		return err
	}
	var xid int64
	err = worker.tx.QueryRowContext(ctx, "SELECT TRX_ID FROM V$SESSIONS WHERE SESS_ID=SESSID()").Scan(&xid)
	if err != nil {
		_ = worker.Rollback()
		_ = owner.Rollback()
		return err
	}
	limit, want := 5*time.Second, context.Canceled
	if timeout {
		limit = 1500 * time.Millisecond
		want = context.DeadlineExceeded
	}
	task, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- worker.update(task, 1) }()
	wait, stop := context.WithTimeout(ctx, limit)
	waitErr := f.wait(wait, owner.sid, worker.sid)
	seen := waitErr == nil && task.Err() == nil
	stop()
	if !timeout || !seen {
		cancel()
	}
	<-task.Done()
	grace, finish := context.WithTimeout(ctx, 3*time.Second)
	defer finish()
	var result error
	select {
	case result = <-done:
	case <-grace.Done():
		_ = owner.Rollback()
		<-done
		_ = worker.Rollback()
		return errInterrupt
	}
	// Observe first. An explicit rollback must not be mistaken for server
	// cancellation. Both transactions are retired after the observation.
	defer worker.Rollback()
	defer owner.Rollback()
	if waitErr != nil {
		return waitErr
	}
	if !seen || result == nil || !errors.Is(task.Err(), want) || xid <= 0 {
		return errInterrupt
	}
	for {
		var n int
		err = f.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM V$TRX WHERE ID=?", xid).Scan(&n)
		if err != nil {
			return err
		}
		if grace.Err() != nil {
			return errInterrupt
		}
		if n == 0 {
			return f.unchanged(ctx)
		}
		select {
		case <-grace.Done():
			return errInterrupt
		case <-time.After(20 * time.Millisecond):
		}
	}
}
