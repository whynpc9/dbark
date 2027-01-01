//go:build dm8

package failure

import (
	"errors"

	"gitee.com/chunanyong/dm"
)

func init() {
	vendor = func(err error) (Class, bool) {
		var de *dm.DmError
		if !errors.As(err, &de) {
			return "", false
		}
		switch de.ErrCode {
		case -6403: // two-session deadlock observed by the DM8 probe
			return Transaction, true
		case dm.ECGO_COMMUNITION_ERROR.ErrCode, dm.ECGO_CONNECTION_CLOSED.ErrCode, dm.ECGO_INVALID_CONN.ErrCode:
			return Connection, true
		}
		return Permanent, true
	}
}
