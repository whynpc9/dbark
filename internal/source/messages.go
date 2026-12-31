package source

import (
	"context"
	"errors"
	"sync/atomic"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

var ErrWarning = errors.New("source statement returned a warning")

type noticeKey struct{}
type noticeSink struct{}

// go-mssqldb delivers SQL Server INFO tokens to its context logger even
// when Rows.Err is nil. Install once before any connectors are in use.
// Never retain or log the text, which may contain data or SQL literals.
func init() { mssql.SetContextLogger(noticeSink{}) }

func (noticeSink) Log(ctx context.Context, category msdsn.Log, _ string) {
	if category == msdsn.LogMessages && ctx != nil {
		if flag, ok := ctx.Value(noticeKey{}).(*atomic.Bool); ok {
			flag.Store(true)
		}
	}
}

// CheckMessages scopes the warning bit to a single data statement. Check
// it after consuming the stream, including any notices after the final row.
func CheckMessages(ctx context.Context) (context.Context, func() error) {
	var flag atomic.Bool
	return context.WithValue(ctx, noticeKey{}, &flag), func() error {
		if flag.Load() {
			return ErrWarning
		}
		return nil
	}
}
