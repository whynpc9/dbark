//go:build !linux

package testkit

import "testing"

// RunTTY needs the Linux pseudo terminal interface.
func (b Binary) RunTTY(t testing.TB, dir string, env []string, prompt, answer string, args ...string) Output {
	t.Helper()
	t.Skip("requires Linux")
	return Output{}
}

func (b Binary) RunTTYWith(t testing.TB, dir string, env []string, prompt string, answer func() string, args ...string) Output {
	t.Helper()
	return b.RunTTY(t, dir, env, prompt, "", args...)
}
