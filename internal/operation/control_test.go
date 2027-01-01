package operation

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestInterrupt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, c := Start(t.Context(), io.Discard)
		defer c.Close()
		first, _ := Begin(ctx)
		second, _ := Begin(ctx)
		c.Interrupt(time.Second)
		first()
		if _, err := Begin(ctx); !errors.Is(err, ErrStopping) || ctx.Err() != nil {
			t.Fatal("grace period admitted new work or cancelled an active transaction")
		}
		second()
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("last transaction did not end grace period")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		ctx, c := Start(t.Context(), io.Discard)
		defer c.Close()
		leave, _ := Begin(ctx)
		defer leave()
		start := time.Now()
		c.Interrupt(3 * time.Second)
		<-ctx.Done()
		if time.Since(start) != 3*time.Second {
			t.Fatal("wrong grace period")
		}
	})
}

func TestProgress(t *testing.T) {
	var log bytes.Buffer
	ctx, c := Start(t.Context(), &log)
	Confirmed(ctx, 4)
	Read(ctx, 7)
	Confirmed(ctx, 3)
	Verified(ctx, 2)
	c.Close()
	if !strings.Contains(log.String(), "read_rows=7 committed_rows=4 verified_rows=2") || strings.Contains(log.String(), "%") {
		t.Fatal(log.String())
	}
}
