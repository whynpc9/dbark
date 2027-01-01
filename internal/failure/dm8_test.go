//go:build dm8

package failure

import (
	"testing"

	"gitee.com/chunanyong/dm"
)

func TestDM8Codes(t *testing.T) {
	for code, want := range map[int32]Class{-6403: Transaction, 6001: Connection, 6060: Connection, -6602: Permanent, -7001: Permanent} {
		if got := Classify(&dm.DmError{ErrCode: code, ErrText: "deadlock"}); got != want {
			t.Errorf("DM %d: %s", code, got)
		}
	}
}
