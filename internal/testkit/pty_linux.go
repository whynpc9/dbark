package testkit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// RunTTY runs the binary with a real terminal as its input and diagnostics.
// Each answer is typed after the process has printed the matching prompt.
// Stderr of the result is everything the terminal showed.
func (b Binary) RunTTY(t testing.TB, dir string, env []string, prompt, answer string, args ...string) Output {
	t.Helper()
	return b.RunTTYWith(t, dir, env, prompt, func() string { return answer }, args...)
}

// RunTTYWith asks for the answer while the process is waiting for it.
func (b Binary) RunTTYWith(t testing.TB, dir string, env []string, prompt string, answer func() string, args ...string) Output {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	fd := int(master.Fd())
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err == nil {
		err = unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, string(b), args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	var stdout bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, &stdout, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	var shown strings.Builder
	typed := false
	buf := make([]byte, 4096)
	for { // the read fails once the process has closed its side
		n, err := master.Read(buf)
		shown.Write(buf[:n])
		if !typed && strings.Contains(shown.String(), prompt) {
			typed = true
			if _, err := master.WriteString(answer() + "\n"); err != nil {
				t.Fatal(err)
			}
		}
		if err != nil {
			break
		}
	}
	err = cmd.Wait()
	var exit *exec.ExitError
	if ctx.Err() != nil || err != nil && !errors.As(err, &exit) {
		t.Fatalf("run on a terminal: %v", err)
	}
	return Output{cmd.ProcessState.ExitCode(), stdout.String(), shown.String()}
}
