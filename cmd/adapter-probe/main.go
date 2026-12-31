// Command adapter-probe records the capabilities of one live database driver.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/whynpc9/dbark/internal/cli"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/probe"
	"github.com/whynpc9/dbark/internal/source"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, out, log io.Writer) int {
	f := flag.NewFlagSet("adapter-probe", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	kind := f.String("source", "", "source adapter")
	dir := f.String("out", "", "new evidence directory")
	ca := f.String("ca-file", "", "custom PEM trust root")
	n := f.Int("value-bytes", 8<<20, "synthetic size per large column")
	var ref config.Credential
	f.StringVar(&ref.Env, "dsn-env", "", "DSN environment variable")
	f.StringVar(&ref.File, "dsn-file", "", "private DSN file")
	if f.Parse(args) != nil || f.NArg() != 0 || *dir == "" || *n < 1 || *n > probe.MaxValueBytes {
		fmt.Fprintln(log, "usage: adapter-probe --source sqlserver|postgresql (--dsn-env NAME | --dsn-file FILE) [--ca-file FILE] [--value-bytes N] --out DIR")
		return cli.Usage
	}
	if _, ok := source.Driver(*kind); !ok {
		fmt.Fprintln(log, "expected sqlserver or postgresql")
		return cli.Usage
	}
	dsn, err := ref.Resolve()
	if err != nil {
		fmt.Fprintln(log, "expected a valid credential reference")
		return cli.Usage
	}
	db, err := source.Open(*kind, dsn, *ca)
	if err != nil {
		fmt.Fprintln(log, "invalid or unsafe source URL or trust root")
		return cli.Usage
	}
	defer db.Close()
	fmt.Fprintln(log, "checking source session, synthetic values and cancellation")
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	report, ok, err := probe.RunSource(ctx, db, *kind, *n)
	if err != nil {
		fmt.Fprintln(log, "cannot establish driver and build identity")
		return cli.Unsafe
	}
	if report.Publish(*dir) != nil {
		fmt.Fprintln(log, "cannot publish to a new evidence directory")
		return cli.Unsafe
	}
	status, code := "source_contract_passed", cli.OK
	if !ok {
		status, code = "source_contract_blocked", cli.Blocked
	}
	if ctx.Err() == context.Canceled {
		status, code = "interrupted", cli.Interrupted
	}
	result := struct {
		cli.Result
		ID string `json:"profile_id"`
	}{cli.Result{Status: status}, report.Profile.ID}
	if json.NewEncoder(out).Encode(result) != nil {
		return cli.Unsafe
	}
	return code
}
