package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/whynpc9/dbark/internal/operation"
)

type command func(context.Context, []string, io.Writer, io.Writer) int

func interruptible(run command, args []string, stdout, stderr io.Writer) int {
	ctx, c := operation.Start(context.Background(), stderr)
	defer c.Close()
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, ok := <-signals; !ok {
			return
		}
		c.Interrupt(3 * time.Second)
		fmt.Fprintln(c, "interrupt received, stopping new chunks (3s grace). Interrupt again to force exit with unresolved transactions")
		if _, ok := <-signals; ok {
			// Never manufacture a rollback. Resume must inspect the target
			// even if killing the process leaves no local outcome record.
			os.Exit(Interrupted)
		}
	}()
	code := run(ctx, args, stdout, c)
	signal.Stop(signals)
	close(signals)
	<-done
	select {
	case <-operation.Stopping(ctx):
		return Interrupted
	default:
		return code
	}
}
