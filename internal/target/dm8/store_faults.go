//go:build dm8 && dbarkfaults

// Only the disposable process tests build this alternative Store factory.
// They control the proxy and the child process, including SIGKILL, from
// outside the binary. Never synthesize a commit outcome inside the driver.
package dm8

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"os"
	"sync/atomic"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/target"
)

func (m *migration) Store(w load.Work) target.Store[capture.Row] {
	s := &chunkStore{migration: m, work: w}
	selector := os.Getenv("DBARK_TEST_CHUNK")
	if w.Chunk.ID != selector && !(selector == "direct_second" && w.Entry.Direct != nil && w.Chunk.ID == w.Generation.BatchID(1)) {
		return s
	}
	return &faultStore{s}
}

type faultStore struct{ *chunkStore }

// The relay accepts one connection. A retry must use a newly initialized
// physical session, without faulting the same chunk a second time.
var proxyUsed atomic.Bool

func (s *faultStore) Begin(ctx context.Context) (target.Tx[capture.Row], error) {
	if proxyUsed.Swap(true) {
		return s.chunkStore.Begin(ctx)
	}
	e := s.endpoint
	addr, err := netip.ParseAddrPort(os.Getenv("DBARK_TEST_PROXY"))
	if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
		return nil, errSession
	}
	e.address = addr.String()
	db := e.pool()
	t, err := s.begin(ctx, db)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &faultTx{chunkTx: t, pool: db}, nil
}

type faultTx struct {
	*chunkTx
	pool   *sql.DB
	paused bool
}

func pause(point string) {
	if point != os.Getenv("DBARK_TEST_POINT") {
		return
	}
	fmt.Fprintln(os.Stderr, "DBARK_PAUSED", point)
	var b [1]byte
	if n, _ := os.Stdin.Read(b[:]); n != 1 || b[0] != 'g' {
		os.Exit(99)
	}
}

func sequenceCheckpoint(after bool) {
	if after {
		pause("after_sequence_alter")
	} else {
		pause("before_sequence_alter")
	}
}

func activationCheckpoint() { pause("before_activation") }

func (t *faultTx) Claim(ctx context.Context, k target.Key) error {
	if os.Getenv("DBARK_TEST_POINT") == "orphan_writer" {
		// Hold a real transaction that has not claimed the upcoming key.
		// Reconciliation of that key alone cannot detect this session.
		var id string
		if err := t.tx.QueryRowContext(ctx, "SELECT CHUNK_ID FROM CHUNK_RECEIPTS WHERE ROW_QTY=2 FOR UPDATE").Scan(&id); err != nil {
			return err
		}
		pause("orphan_writer")
	}
	pause("before_claim")
	if err := t.chunkTx.Claim(ctx, k); err != nil {
		return err
	}
	pause("after_claim")
	return nil
}

func (t *faultTx) Append(ctx context.Context, rows []capture.Row) (target.WriteStats, error) {
	if os.Getenv("DBARK_TEST_POINT") == "slow_append" && !t.paused {
		t.paused = true
		pause("slow_append")
	}
	stats, err := t.chunkTx.Append(ctx, rows)
	if err == nil && os.Getenv("DBARK_TEST_POINT") == "slow_append" {
		fmt.Fprintln(os.Stderr, "DBARK_BATCH", stats.Affected)
	}
	if err == nil && os.Getenv("DBARK_TEST_POINT") == "control_loss" {
		pause("control_loss")
		if err := t.control.Close(); err != nil {
			return stats, err
		}
		<-ctx.Done()
		return stats, context.Cause(ctx)
	}
	if err == nil && os.Getenv("DBARK_TEST_POINT") == "first_row" && stats.Affected == 1 {
		pause("first_row")
		<-ctx.Done()
		return stats, ctx.Err()
	}
	return stats, err
}

func (t *faultTx) Complete(ctx context.Context, r target.Receipt) error {
	pause("before_receipt")
	return t.chunkTx.Complete(ctx, r)
}

func (t *faultTx) Commit() error {
	defer t.pool.Close()
	pause("before_commit")
	return t.chunkTx.Commit()
}

func (t *faultTx) Rollback() error {
	defer t.pool.Close()
	return t.chunkTx.Rollback()
}

func ddlCheckpoint(d creation, rename, after bool) {
	kind := d.kind
	if d.name == d.id {
		kind = "CONTROL"
	}
	action := "create"
	if rename {
		action = "rename"
	}
	when := "before"
	if after {
		when = "after"
	}
	pause(when + "_" + action + "_" + kind)
}

func generationCheckpoint(point string) { pause(point) }
