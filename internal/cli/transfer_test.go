package cli

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/failure"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/target"
)

func TestTransferExitCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{driver.ErrBadConn, Recoverable},
		{deploy.ErrPrivilege, Blocked},
		{deploy.ErrNotReady, Blocked},
		{deploy.ErrAbsent, Recoverable},
		{errors.Join(deploy.ErrNotReady, artifact.ErrInvalid), Unsafe},
		{errors.Join(load.ErrUnknown, driver.ErrBadConn), Unknown},
		{errors.Join(load.ErrGuard, context.Canceled), Unknown},
		{errors.Join(capture.ErrFreeze, context.Canceled), Blocked},
		{target.ErrReceipt, Unsafe},
		{artifact.ErrInvalid, Unsafe},
		{failure.ErrContinuity, Blocked},
		{context.Canceled, Interrupted},
	} {
		var log bytes.Buffer
		if code := transferError(&log, errors.Join(tc.err, errors.New("NEVER_LOG")), Recoverable); code != tc.want || strings.Contains(log.String(), "NEVER_LOG") {
			t.Errorf("err %v, exit %d, log %s", tc.err, code, log.String())
		}
	}
}
