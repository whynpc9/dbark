// Command adapter-probe records the capabilities of one live database driver.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/whynpc9/dbark/internal/cli"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/probe"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/target"
)

var targets = map[string]target.Probe{}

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
	dest := f.String("target", "", "target adapter")
	disposable := f.Bool("disposable-loopback", false, "allow DDL, synthetic writes and faults in an empty local test schema")
	dir := f.String("out", "", "new evidence directory")
	ca := f.String("ca-file", "", "custom PEM trust root")
	n := f.Int("value-bytes", 8<<20, "synthetic size per large column")
	var ref config.Credential
	f.StringVar(&ref.Env, "dsn-env", "", "DSN environment variable")
	f.StringVar(&ref.File, "dsn-file", "", "private DSN file")
	if f.Parse(args) != nil || f.NArg() != 0 || *dir == "" || *n < 1 || *n > probe.MaxValueBytes ||
		(*kind == "") == (*dest == "") || (*dest != "") != *disposable {
		fmt.Fprintln(log, "usage: adapter-probe --source sqlserver|postgresql (--dsn-env NAME | --dsn-file FILE) [--ca-file FILE] [--value-bytes N] --out DIR")
		fmt.Fprintln(log, "or: adapter-probe --target dm8|kingbasees|oceanbase_mysql --disposable-loopback (--dsn-env NAME | --dsn-file FILE) [--ca-file FILE] [--value-bytes N] --out DIR (requires corresponding target build)")
		return cli.Usage
	}
	if _, ok := source.Driver(*kind); *kind != "" && !ok {
		fmt.Fprintln(log, "expected sqlserver or postgresql")
		return cli.Usage
	}
	if *dest != "" && targets[*dest] == nil {
		fmt.Fprintln(log, "expected a compiled target adapter and disposable test connection")
		return cli.Usage
	}
	dsn, err := ref.Resolve()
	if err != nil {
		fmt.Fprintln(log, "expected a valid credential reference")
		return cli.Usage
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if *dest != "" {
		// Avoid destructive tests when the result already cannot be published.
		parent, err := os.Stat(filepath.Dir(*dir))
		if _, exists := os.Lstat(*dir); err != nil || !parent.IsDir() || !os.IsNotExist(exists) {
			fmt.Fprintln(log, "expected a new evidence directory under an existing parent")
			return cli.Unsafe
		}
		fmt.Fprintln(log, "checking disposable target schema, synthetic writes and transaction faults")
		report, ok, err := targets[*dest](ctx, dsn, *ca, *n)
		if errors.Is(err, target.ErrDSN) {
			fmt.Fprintln(log, "invalid disposable target URL, account or trust root")
			return cli.Usage
		}
		return publish(ctx, "target", *dir, report, ok, err, out, log)
	}
	db, err := source.Open(*kind, dsn, *ca)
	if err != nil {
		fmt.Fprintln(log, "invalid or unsafe source URL or trust root")
		return cli.Usage
	}
	defer db.Close()
	fmt.Fprintln(log, "checking source session, synthetic values and cancellation")
	report, ok, err := probe.RunSource(ctx, db, *kind, *n)
	return publish(ctx, "source", *dir, report, ok, err, out, log)
}

func publish(ctx context.Context, role, dir string, report *profile.Report, ok bool, err error, out, log io.Writer) int {
	if err != nil {
		fmt.Fprintln(log, "cannot establish driver and build identity")
		return cli.Unsafe
	}
	if report.Publish(dir) != nil {
		fmt.Fprintln(log, "cannot publish to a new evidence directory")
		return cli.Unsafe
	}
	status, code := role+"_contract_passed", cli.OK
	if !ok {
		status, code = role+"_contract_blocked", cli.Blocked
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
