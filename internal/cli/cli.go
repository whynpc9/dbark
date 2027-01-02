// Package cli owns process status and the separation of progress and JSON.
package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/whynpc9/dbark/internal/config"
)

type Result struct {
	Status          string `json:"status"`
	ReadyForCutover bool   `json:"ready_for_cutover"`
}

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: dbark version [--verbose] | check-config --config FILE [--out FILE] | inspect | plan | capture | apply | status | resume | verify | cleanup | migrate | tui | prog")
		return Usage
	}

	// flag's default errors quote user input, including accidental DSNs.
	flags := flag.NewFlagSet("dbark", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var out string
	flags.StringVar(&out, "out", "", "write JSON to a new file")
	var result any
	switch args[0] {
	case "tui":
		return interactive(args[1:], os.Stdin, stdout, stderr)
	case "prog":
		return prog(args[1:], os.Stdin, stdout, stderr)
	case "migrate":
		return interruptible(migrate, args[1:], stdout, stderr)
	case "cleanup":
		return interruptible(cleanup, args[1:], stdout, stderr)
	case "resume", "status":
		return interruptible(recovery, args, stdout, stderr)
	case "verify":
		return interruptible(verifyRun, args[1:], stdout, stderr)
	case "capture", "apply":
		return interruptible(transfer, args, stdout, stderr)
	case "inspect", "plan":
		return planning(args, stdout, stderr)
	case "version":
		verbose := flags.Bool("verbose", false, "include build and protocol information")
		if flags.Parse(args[1:]) != nil || flags.NArg() != 0 {
			fmt.Fprintln(stderr, "usage: dbark version [--verbose] [--out FILE]")
			return Usage
		}
		result = versionInfo(*verbose)
	case "check-config":
		path := flags.String("config", "", "migration YAML")
		if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || *path == "" {
			fmt.Fprintln(stderr, "usage: dbark check-config --config FILE [--out FILE]")
			return Usage
		}
		fmt.Fprintln(stderr, "checking configuration")
		c, err := config.Load(*path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return Usage
		}
		result = struct {
			Result
			FormatVersion int `json:"format_version"`
		}{Result{Status: "config_valid"}, c.FormatVersion}
	default:
		fmt.Fprintln(stderr, "unknown command")
		return Usage
	}
	if err := writeJSON(stdout, out, result); err != nil {
		fmt.Fprintln(stderr, "cannot write JSON result")
		return Unsafe
	}
	return OK
}

func writeJSON(stdout io.Writer, path string, result any) error {
	if path == "" {
		return json.NewEncoder(stdout).Encode(result)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(f).Encode(result); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
