//go:build kingbasees

// scripts/with-gokb.py includes this file only after checking the vendor ZIP.
package kbdriver

import (
	"database/sql/driver"
	"errors"
	"sync/atomic"

	"kingbase.com/gokb"
)

func connector(dsn string) (driver.Connector, error) {
	return gokb.NewConnector(dsn)
}

func WatchWarnings(raw any, warned *atomic.Bool) {
	gokb.SetNoticeHandler(raw.(driver.Conn), func(e *gokb.Error) {
		if e.Severity == "WARNING" {
			warned.Store(true)
		}
	})
}

func SQLState(err error) string {
	var e *gokb.Error
	if errors.As(err, &e) {
		return string(e.Code)
	}
	return ""
}
