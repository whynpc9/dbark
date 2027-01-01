// Package testkit exercises the deployed process boundary, independent of the
// packages which implement CLI commands or database drivers.
package testkit

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

type Binary string

func Build(t testing.TB, name string) Binary {
	t.Helper()
	return BuildTagged(t, name, "")
}

func BuildTagged(t testing.TB, name, tags string) Binary {
	t.Helper()
	// Qualification runs the staged executables, including for the two
	// source probes. Fault injection always needs a separate test build.
	if dir := os.Getenv("DBARK_RELEASE_BIN"); dir != "" && (tags == "" || tags == filepath.Base(dir)) {
		if !filepath.IsAbs(dir) {
			t.Fatal("release test binaries require an absolute path")
		}
		return Binary(filepath.Join(dir, name))
	}
	path := filepath.Join(t.TempDir(), name)
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	cmd := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-buildvcs=false", "-mod=readonly", "-tags="+tags, "-o", path, "github.com/whynpc9/dbark/cmd/"+name)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, out)
	}
	return Binary(path)
}

type Output struct {
	Code   int
	Stdout string
	Stderr string
}

func (b Binary) Run(t testing.TB, args ...string) Output {
	t.Helper()
	return b.RunEnv(t, nil, args...)
}

func (b Binary) RunEnv(t testing.TB, env []string, args ...string) Output {
	t.Helper()
	return b.RunIn(t, "", env, args...)
}

func (b Binary) RunIn(t testing.TB, dir string, env []string, args ...string) Output {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, string(b), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if ctx.Err() != nil || (err != nil && !errors.As(err, &exit)) {
		t.Fatalf("run %s: %v", filepath.Base(string(b)), err)
	}
	return Output{cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()}
}
