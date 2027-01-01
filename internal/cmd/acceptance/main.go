// Command acceptance runs the PRD §14 matrix against disposable fixtures.
// It is a development tool. A production dbark binary never imports it.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/testkit/pilot"
)

const module = "github.com/whynpc9/dbark/"

func main() {
	name := flag.String("route", "", "source-target pair")
	flag.Parse()
	r, ok := suite(*name)
	if !ok || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "no acceptance suite for this route")
		os.Exit(2)
	}
	if err := run(r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func suite(name string) (route, bool) {
	switch name {
	case "sqlserver-oceanbase_mysql":
		return sqlServerOceanBase(), true
	case "postgresql-oceanbase_mysql":
		return postgresOceanBase(), true
	case "sqlserver-kingbasees":
		return sqlServerKingbase(), true
	case "postgresql-dm8":
		return postgresDM8(), true
	case "sqlserver-dm8":
		return sqlServerDM8(), true
	case "postgresql-kingbasees":
		return postgresKingbase(), true
	default:
		return route{}, false
	}
}

func testCommand(r route, args []string) *exec.Cmd {
	// The wrapper verifies the licensed archive, then installs its private
	// modfile and overlay only for go test and the binaries built by it.
	if r.Target == "kingbasees" {
		return exec.Command("python3", append([]string{"scripts/with-gokb.py", "go"}, args...)...)
	}
	return exec.Command("go", args...)
}

func run(r route) error {
	if err := r.validate(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "dbark-acceptance-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	start := time.Now().UTC()
	path := filepath.Join(dir, "pilot.json")
	tests := r.tests()
	var pkgs, roots []string
	for _, name := range tests {
		pkg, root, _ := strings.Cut(name, ".")
		if strings.Contains(root, "/") {
			continue
		}
		pkgs = append(pkgs, "./"+pkg)
		roots = append(roots, root)
	}
	// The same process suite exercises multiple scenarios. Don't rerun
	// shared fixtures once per case. Disable cached test results.
	args := []string{"test", "-json", "-mod=readonly", "-tags=" + r.Tags, "-count=1", "-p=1", "-timeout=90m", "-run", "^(" + strings.Join(roots, "|") + ")$"}
	cmd := testCommand(r, append(args, slices.Compact(pkgs)...))
	cmd.Env = append(os.Environ(), r.Env...)
	cmd.Env = append(cmd.Env, "CGO_ENABLED=0", "GOFLAGS=", "DBARK_PILOT_RECORD="+path)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	check := observe(stdout, tests)
	// Drain on malformed input so Wait cannot block behind a full pipe.
	_, _ = io.Copy(io.Discard, stdout)
	if err := errors.Join(check, cmd.Wait()); err != nil {
		return err
	}

	data, err := artifact.ReadFile(path, 1<<20)
	if err != nil {
		return err
	}
	var record pilot.Record
	if artifact.Decode(data, &record) != nil {
		return errors.New("invalid pilot measurement")
	}
	if err := record.Validate(r.Source, r.Target); err != nil {
		return err
	}
	type result struct {
		scenario
		Outcome string `json:"outcome"`
	}
	var results []result
	for _, c := range r.Cases {
		status := "passed"
		if len(c.Tests) == 0 {
			status = "not_applicable"
		}
		results = append(results, result{c, status})
	}
	report := struct {
		Route    string       `json:"route"`
		Scope    string       `json:"scope"`
		Started  time.Time    `json:"started_at"`
		Finished time.Time    `json:"finished_at"`
		Pilot    pilot.Record `json:"pilot"`
		Cases    []result     `json:"cases"`
	}{r.Source + "-" + r.Target, "restricted_pilot", start, time.Now().UTC(), record, results}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

// Do not forward test Output. It may contain a failed redaction assertion.
// Match each case to a terminal Go test event from the exact package.
func observe(src io.Reader, tests []string) error {
	want := map[string]bool{}
	for _, test := range tests {
		want[test] = false
	}
	dec := json.NewDecoder(src)
	var failed bool
	for {
		var e struct{ Action, Package, Test string }
		err := dec.Decode(&e)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		pkg, ok := strings.CutPrefix(e.Package, module)
		if !ok {
			return errors.New("unexpected package in test stream")
		}
		name := pkg + "." + e.Test
		_, selected := want[name]
		switch e.Action {
		case "skip", "fail", "build-fail":
			failed = true
			if selected || e.Test == "" {
				fmt.Fprintln(os.Stderr, e.Action, name)
			}
		case "run", "pass":
			if selected && e.Action == "pass" {
				want[name] = true
			}
			if selected && !strings.Contains(e.Test, "/") {
				fmt.Fprintln(os.Stderr, e.Action, name)
			}
		}
	}
	if failed {
		return fmt.Errorf("acceptance requires every selected test and subtest to pass")
	}
	for _, test := range tests {
		if !want[test] {
			return fmt.Errorf("no pass observed for %s", test)
		}
	}
	return nil
}
