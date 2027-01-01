//go:build kingbasees && dbarkfaults

// The process tests pause a real writer and operate a one-use TCP relay.
// The regular adapter handles every driver call, including COMMIT.
package kingbase

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"sync/atomic"

	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/target"
)

type faultStore struct{ *chunkStore }
type faultTx struct {
	*chunkTx
	paused bool
}

// Route only the controller through the single-use relay. Receipt reads
// and worker sessions must still connect to the real fixture directly.
func (e endpoint) controller() endpoint {
	if os.Getenv("DBARK_TEST_POINT") == "kb_before_table_commit" {
		addr, err := netip.ParseAddrPort(os.Getenv("DBARK_TEST_PROXY"))
		if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
			os.Exit(98)
		}
		e.address = addr.String()
	}
	return e
}

func (m *migration) Store(w load.Work) target.Store[capture.Row] {
	s := &chunkStore{m, w}
	if w.Chunk.ID == os.Getenv("DBARK_TEST_CHUNK") {
		return &faultStore{s}
	}
	return s
}

var used atomic.Bool

func (s *faultStore) Begin(ctx context.Context) (target.Tx[capture.Row], error) {
	if used.Swap(true) {
		return s.chunkStore.Begin(ctx)
	}
	addr, err := netip.ParseAddrPort(os.Getenv("DBARK_TEST_PROXY"))
	if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
		return nil, target.ErrDSN
	}
	pause("before_session")
	t, err := s.begin(ctx, addr.String())
	if err != nil {
		return nil, err
	}
	return &faultTx{chunkTx: t}, nil
}

func pause(point string) {
	if os.Getenv("DBARK_TEST_POINT") != point {
		return
	}
	fmt.Fprintln(os.Stderr, "DBARK_PAUSED", point)
	var b [1]byte
	if n, _ := os.Stdin.Read(b[:]); n != 1 || b[0] != 'g' {
		os.Exit(99)
	}
}

func (t *faultTx) Claim(ctx context.Context, k target.Key) error {
	pause("before_claim")
	if err := t.chunkTx.Claim(ctx, k); err != nil {
		return err
	}
	pause("after_claim")
	return nil
}

func (t *faultTx) Append(ctx context.Context, rows []capture.Row) (target.WriteStats, error) {
	if !t.paused {
		t.paused = true
		pause("slow_append")
	}
	stats, err := t.chunkTx.Append(ctx, rows)
	if err == nil && os.Getenv("DBARK_TEST_POINT") == "slow_append" {
		fmt.Fprintln(os.Stderr, "DBARK_BATCH", stats.Affected)
	}
	if err == nil && stats.Affected == 1 && os.Getenv("DBARK_TEST_POINT") == "first_row" {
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
	pause("before_commit")
	return t.chunkTx.Commit()
}

func preparationCheckpoint() { pause("after_ddl") }

func sequenceCheckpoint() { pause("after_setval") }

func beforeTableReceipt() { pause("kb_before_table_receipt") }
func beforeTableCommit()  { pause("kb_before_table_commit") }
