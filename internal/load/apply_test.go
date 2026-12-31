package load

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/plan"
)

func TestBoundedDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var chunks []capture.Chunk
	for i := range 31 {
		chunks = append(chunks, capture.Chunk{ID: fmt.Sprint(i)})
	}
	var mu sync.Mutex
	started := make(map[string]int)
	var active, peak int
	both := make(chan struct{})
	err := dispatch(ctx, 2, chunks, func(ctx context.Context, c capture.Chunk) error {
		mu.Lock()
		active++
		peak = max(peak, active)
		started[c.ID]++
		if len(started) == 2 {
			close(both)
		}
		mu.Unlock()
		select {
		case <-both:
		case <-ctx.Done():
			return ctx.Err()
		}
		mu.Lock()
		active--
		mu.Unlock()
		return nil
	})
	if err != nil || peak != 2 || active != 0 || len(started) != len(chunks) {
		t.Fatalf("peak=%d remaining=%d requested=%d: %v", peak, active, len(started), err)
	}
	for _, chunk := range chunks {
		if started[chunk.ID] != 1 {
			t.Fatal("chunk skipped or repeated")
		}
	}
}

func TestDispatchWaitsForAmbiguousOutcome(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	active := make(chan struct{})
	chunks := []capture.Chunk{{ID: "commit"}, {ID: "drift"}, {ID: "must not start"}}
	err := dispatch(ctx, 2, chunks, func(ctx context.Context, c capture.Chunk) error {
		calls.Add(1)
		if c.ID == "commit" {
			close(active)
			<-ctx.Done()
			return ErrUnknown
		}
		select {
		case <-active:
			return artifact.ErrInvalid
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if ctx.Err() != nil || !errors.Is(err, ErrUnknown) || calls.Load() != 2 {
		t.Fatalf("lost UNKNOWN or continued after failure: calls=%d err=%v", calls.Load(), err)
	}
}

func TestClaimDescriptor(t *testing.T) {
	id := Identity{RunID: "run", PlanHash: "approved", CaptureHash: "sealed", EpochHash: "frozen"}
	g := Generation{TableID: "orders", Number: 1, PhysicalID: 12}
	c := capture.Chunk{ID: "chunk", Rows: 10, Digest: "data"}
	key := func(id Identity, gen Generation, chunk capture.Chunk) string {
		t.Helper()
		w, err := id.Work(plan.Entry{}, gen, chunk)
		if err != nil || w.Key.ID != c.ID || w.Key.Descriptor == "" {
			t.Fatal("missing key", err)
		}
		return w.Key.Descriptor
	}
	original := key(id, g, c)
	for _, field := range []*string{&id.RunID, &id.PlanHash, &id.CaptureHash, &id.EpochHash, &g.TableID, &c.Digest} {
		saved := *field
		*field = "changed"
		if key(id, g, c) == original {
			t.Fatal("descriptor reused across identities")
		}
		*field = saved
	}
	g.Number++
	if key(id, g, c) == original {
		t.Fatal("descriptor reused across generations")
	}
	g.Number--
	g.PhysicalID++
	if key(id, g, c) == original {
		t.Fatal("descriptor reused across physical tables")
	}
	g.PhysicalID--
	c.Rows++
	if key(id, g, c) == original {
		t.Fatal("descriptor reused across different row counts")
	}
}
