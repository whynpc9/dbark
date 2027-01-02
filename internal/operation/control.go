// Package operation coordinates chunk admission, graceful interruption and
// terminal progress for one invocation. Only the CLI owns process signals.
package operation

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

type key struct{}

var ErrStopping = errors.New("chunk scheduling stopped")

type Control struct {
	mu       sync.Mutex
	cancel   context.CancelFunc
	stopping chan struct{}
	active   int
	timer    *time.Timer

	logMu                     sync.Mutex
	log                       io.Writer
	read, confirmed, verified int64
	last                      time.Time
	stage                     string
}

// Snapshot is the current state of an invocation for a live display. Each
// count keeps the meaning of the corresponding progress line.
type Snapshot struct {
	Stage                     string
	Read, Confirmed, Verified int64
}

// Start creates an invocation. Without a control, library callers retain
// normal context cancellation and produce no terminal output.
func Start(parent context.Context, log io.Writer) (context.Context, *Control) {
	ctx, cancel := context.WithCancel(parent)
	c := &Control{cancel: cancel, stopping: make(chan struct{}), log: log}
	return context.WithValue(ctx, key{}, c), c
}

func control(ctx context.Context) *Control {
	c, _ := ctx.Value(key{}).(*Control)
	return c
}

func Stopping(ctx context.Context) <-chan struct{} {
	if c := control(ctx); c != nil {
		return c.stopping
	}
	return nil
}

// Interrupt closes admission atomically with respect to Begin. Only the
// transactions already admitted receive a grace period.
func (c *Control) Interrupt(grace time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.stopping:
		return
	default:
		close(c.stopping)
	}
	if c.active == 0 {
		c.cancel()
	} else {
		c.timer = time.AfterFunc(grace, c.cancel)
	}
}

func Begin(ctx context.Context) (func(), error) {
	c := control(ctx)
	if c == nil {
		return func() {}, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.stopping:
		return nil, ErrStopping
	default:
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.active++
	return c.leave, nil
}

func (c *Control) leave() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active--
	if c.active == 0 && c.timer != nil {
		c.timer.Stop()
		c.cancel()
	}
}

func (c *Control) Close() {
	c.cancel()
	c.mu.Lock()
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
	c.logMu.Lock()
	defer c.logMu.Unlock()
	if !c.last.IsZero() {
		c.progress()
	}
}

// Write serializes diagnostics with progress from concurrent workers.
func (c *Control) Write(b []byte) (int, error) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	return c.log.Write(b)
}

func Retry(ctx context.Context, class string, next int, delay time.Duration) {
	if c := control(ctx); c != nil {
		fmt.Fprintf(c, "retry class=%s attempt=%d backoff_ms=%d\n", class, next, delay.Milliseconds())
	}
}

// RowCounter records rows when they are read, including partial batches
// that never make it to a writer. Flush once on every return path. Buffer
// small increments to avoid locking the terminal for every row.
func RowCounter(ctx context.Context) (next, flush func()) {
	var pending int64
	flush = func() {
		if pending != 0 {
			Read(ctx, pending)
			pending = 0
		}
	}
	next = func() {
		pending++
		if pending == 1024 {
			flush()
		}
	}
	return next, flush
}

// Read counts source rows consumed, including a repeated read after a
// rollback. Confirmed is an absolute ledger-backed total, including resume.
// Verified counts only independently matched rows.
func Read(ctx context.Context, rows int64)      { update(ctx, rows, 0, 0) }
func Confirmed(ctx context.Context, rows int64) { update(ctx, 0, rows, 0) }
func Verified(ctx context.Context, rows int64)  { update(ctx, 0, 0, rows) }

func update(ctx context.Context, read, confirmed, verified int64) {
	c := control(ctx)
	if c == nil {
		return
	}
	c.logMu.Lock()
	defer c.logMu.Unlock()
	c.read += read
	c.confirmed = max(c.confirmed, confirmed)
	c.verified += verified
	if time.Since(c.last) >= time.Second {
		c.progress()
		c.last = time.Now()
	}
}

// Stage names the workflow step that an invocation has entered.
func Stage(ctx context.Context, name string) {
	if c := control(ctx); c != nil {
		c.logMu.Lock()
		defer c.logMu.Unlock()
		c.stage = name
	}
}

func (c *Control) Snapshot() Snapshot {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	return Snapshot{c.stage, c.read, c.confirmed, c.verified}
}

func (c *Control) progress() {
	fmt.Fprintf(c.log, "progress read_rows=%d committed_rows=%d verified_rows=%d\n", c.read, c.confirmed, c.verified)
}
