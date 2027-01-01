package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
)

func planning(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	path := f.String("config", "", "migration YAML")
	out := f.String("out", "", "new file or directory")
	var input string
	if args[0] == "plan" {
		f.StringVar(&input, "inventory", "", "source inventory")
	}
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || *path == "" || *out == "" || (args[0] == "plan" && input == "") {
		fmt.Fprintln(stderr, "usage: dbark inspect --config FILE --out FILE | plan --config FILE --inventory FILE --out DIR")
		return Usage
	}
	c, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Usage
	}
	if c.Source.Kind != source.SQLServer || c.Target.Kind != "dm8" {
		fmt.Fprintln(stderr, "this route requires SQL Server and DM8")
		return Blocked
	}
	if args[0] == "inspect" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return inspect(ctx, c, *out, stdout, stderr)
	}
	fmt.Fprintln(stderr, "verifying inventory and offline target evidence")
	inv, err := catalog.Read(input)
	if err != nil {
		fmt.Fprintln(stderr, "cannot verify inventory")
		return Unsafe
	}
	r, err := profile.Read(c.Target.ProfileFile)
	if err != nil {
		fmt.Fprintln(stderr, "cannot verify target profile or evidence")
		return Unsafe
	}
	p, err := plan.Build(inv, c, r)
	if err != nil {
		fmt.Fprintln(stderr, "inventory does not match configuration")
		return Unsafe
	}
	return publishPlan(p, *out, stdout, stderr)
}

func publishPlan(p plan.Plan, out string, stdout, stderr io.Writer) int {
	if p.Publish(out) != nil {
		fmt.Fprintln(stderr, "cannot publish to a new plan directory")
		return Unsafe
	}
	var direct, pending []string
	for _, o := range p.Tables() {
		if o.Direct != nil {
			direct = append(direct, o.StableID)
		} else if o.Spool {
			pending = append(pending, o.StableID)
		}
	}
	if len(pending) != 0 {
		fmt.Fprintf(stderr, "%d unkeyed table(s) will use encrypted spools. With table_generation, an interruption before the table receipt requires a full restart of that table and space for old copies.\n", len(pending))
	}
	if len(direct) != 0 {
		fmt.Fprintf(stderr, "Direct transfer selected for %d unkeyed table(s). Interruption before the table receipt requires a full table restart and a new physical copy. Old copies are retained.\n", len(direct))
	}
	result := struct {
		Result
		PlanHash        string   `json:"plan_hash"`
		Executable      bool     `json:"executable"`
		Restart         []string `json:"restart_whole_table,omitempty"`
		RestartIfDirect []string `json:"restart_whole_table_if_direct,omitempty"`
	}{Result{Status: p.Status}, p.PlanHash, p.Executable, direct, pending}
	if json.NewEncoder(stdout).Encode(result) != nil {
		return Unsafe
	}
	if !p.Executable {
		return Blocked
	}
	return OK
}

func inspect(ctx context.Context, c config.Config, out string, stdout, stderr io.Writer) int {
	inv, code := writeInventory(ctx, c, out, stderr)
	if code != OK {
		return code
	}
	result := struct {
		Result
		InventoryHash string `json:"inventory_hash"`
		Complete      bool   `json:"inventory_complete"`
		Objects       int    `json:"object_count"`
	}{Result{Status: inv.Status}, inv.InventoryHash, inv.Complete, len(inv.Objects)}
	if json.NewEncoder(stdout).Encode(result) != nil {
		return Unsafe
	}
	if !inv.Complete {
		return Blocked
	}
	return OK
}

// A successfully published inventory may still be incomplete. The caller
// reports that decision separately from failures to read or write the catalog.
func writeInventory(ctx context.Context, c config.Config, out string, stderr io.Writer) (catalog.Inventory, int) {
	dsn, err := c.Source.Resolve()
	if err != nil {
		fmt.Fprintln(stderr, "cannot resolve source credential")
		return catalog.Inventory{}, Usage
	}
	db, err := source.Open(c.Source.Kind, dsn, c.Source.CAFile)
	if err != nil {
		fmt.Fprintln(stderr, "invalid source URL or trust root")
		return catalog.Inventory{}, Usage
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	fmt.Fprintln(stderr, "reading SQL Server catalog and effective permissions")
	inv, err := catalog.InspectSQLServer(ctx, db, c.Source.Schemas, c.Source.ExpectedObjects)
	if ctx.Err() == context.Canceled {
		return catalog.Inventory{}, Interrupted
	}
	if err != nil {
		if source.IsCertificateError(c.Source.Kind, err) {
			fmt.Fprintln(stderr, "source TLS verification failed")
			return catalog.Inventory{}, Unsafe
		}
		fmt.Fprintln(stderr, "cannot read SQL Server catalog (requires SQL Server 2022 or later)")
		return catalog.Inventory{}, Blocked
	}
	data, err := json.MarshalIndent(inv, "", "  ")
	if err != nil || len(data) >= catalog.MaxBytes || artifact.WriteNew(out, append(data, '\n')) != nil {
		fmt.Fprintln(stderr, "cannot publish to a new inventory file")
		return catalog.Inventory{}, Unsafe
	}
	return inv, OK
}
