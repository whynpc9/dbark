//go:build !linux

package testkit

import "testing"

// RunTTY needs the Linux pseudo terminal interface.
func (b Binary) RunTTY(t testing.TB, dir string, env []string, prompt, answer string, args ...string) Output {
	t.Helper()
	t.Skip("requires Linux")
	return Output{}
}
