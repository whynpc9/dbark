package sqlprobe

import (
	"context"
	"errors"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
)

func (f *fixture) reconnect(ctx context.Context) error {
	p, err := faultproxy.Start(ctx, f.address)
	if err != nil {
		return err
	}
	defer p.Close()
	c, err := f.fresh(ctx, p.Address())
	if err != nil {
		return err
	}
	defer c.Close()
	p.Close()
	var one int
	if c.QueryRowContext(ctx, "SELECT 1").Scan(&one) == nil {
		return errSession
	}
	fresh, err := f.fresh(ctx, f.address)
	if err != nil {
		return err
	}
	defer fresh.Close()
	if fresh.sid == c.sid {
		return errSession
	}
	return fresh.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

func (f *fixture) locked(ctx context.Context, id int) (*transaction, error) {
	s := &store{fixture: f}
	tx, err := s.Begin(ctx)
	if err != nil {
		return nil, err
	}
	t := tx.(*transaction)
	if err = t.update(ctx, id); err != nil {
		_ = t.Rollback()
		return nil, err
	}
	return t, nil
}

func (t *transaction) update(ctx context.Context, id int) error {
	r, err := t.tx.ExecContext(ctx, t.bind("UPDATE "+t.locks+" SET marker=marker+1 WHERE id=?"), id)
	return t.check(ctx, r, err, 1)
}

func (f *fixture) unchanged(ctx context.Context) error {
	var n int
	if err := f.control.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+f.locks+" WHERE id IN (1,2) AND marker=0").Scan(&n); err != nil {
		return err
	}
	if n != 2 {
		return errValue
	}
	return nil
}

func (f *fixture) deadlock(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	a, err := f.locked(ctx, 1)
	if err != nil {
		return err
	}
	b, err := f.locked(ctx, 2)
	if err != nil {
		_ = a.Rollback()
		return err
	}
	type outcome struct{ write, rollback error }
	done := make(chan outcome, 2)
	run := func(t *transaction, id int) {
		write := t.update(ctx, id)
		done <- outcome{write, t.Rollback()}
	}
	go run(a, 2)
	wait, stop := context.WithTimeout(ctx, 3*time.Second)
	err = f.waitFor(wait, b.s.sid, func() int64 { return a.s.sid })
	stop()
	if err != nil {
		_ = b.Rollback()
		<-done
		return err
	}
	go run(b, 1)
	x, y := <-done, <-done
	if x.write == nil {
		x, y = y, x
	}
	if !f.engine.deadlock(x.write) || y.write != nil {
		return errors.Join(errValue, x.write, y.write)
	}
	return errors.Join(x.rollback, y.rollback, f.unchanged(ctx))
}

var errInterrupt = errors.New("cancellation not confirmed on the server")

// Keep the blocker alive. Before *any* explicit rollback, confirm that the
// original transaction vanished server-side, not just that Go returned.
func (f *fixture) interrupt(ctx context.Context, timeout bool) error {
	owner, err := f.locked(ctx, 1)
	if err != nil {
		return err
	}
	defer owner.Rollback()
	worker, err := f.locked(ctx, 2)
	if err != nil {
		return err
	}
	defer worker.Rollback()
	var live int
	if err = f.control.QueryRowContext(ctx, f.active, worker.s.sid, worker.xid).Scan(&live); err != nil || live != 1 {
		return errors.Join(errSession, err)
	}
	limit, want := 5*time.Second, context.Canceled
	if timeout {
		limit, want = 1500*time.Millisecond, context.DeadlineExceeded
	}
	task, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type result struct{ write, cause error }
	done := make(chan result, 1)
	go func() {
		err := worker.update(task, 1)
		done <- result{err, task.Err()}
	}()
	wait, stop := context.WithTimeout(ctx, limit)
	err = f.waitFor(wait, owner.s.sid, func() int64 { return worker.s.sid })
	stop()
	seen := err == nil && task.Err() == nil
	if !timeout || !seen {
		cancel()
	}
	<-task.Done()
	grace, finish := context.WithTimeout(ctx, 5*time.Second)
	defer finish()
	select {
	case result := <-done:
		if !seen || result.write == nil || !errors.Is(result.cause, want) {
			return errors.Join(errInterrupt, err)
		}
	case <-grace.Done():
		_ = owner.Rollback()
		<-done
		return errInterrupt
	}
	for {
		var n int
		if err = f.control.QueryRowContext(ctx, f.active, worker.s.sid, worker.xid).Scan(&n); err != nil {
			return err
		}
		if grace.Err() != nil {
			return errInterrupt
		}
		if n == 0 {
			if err = f.control.QueryRowContext(ctx, f.active, owner.s.sid, owner.xid).Scan(&live); err != nil || live != 1 {
				return errors.Join(errInterrupt, err)
			}
			return f.unchanged(ctx)
		}
		select {
		case <-grace.Done():
			return errInterrupt
		case <-time.After(25 * time.Millisecond):
		}
	}
}
