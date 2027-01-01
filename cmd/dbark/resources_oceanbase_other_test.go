//go:build oceanbase && !linux

package main_test

import "testing"

func (oceanSuite) backpressure(t *testing.T) {
	t.Skip("acceptance reads /proc process memory on Linux")
}
