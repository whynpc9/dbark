package source

import (
	"context"
	"database/sql/driver"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
)

// go-mssqldb v1.12.0 formats encrypt=true handshake failures with %v.
// Preserve the underlying socket error without treating TLS policy failures
// as disconnects. Each concurrent Connect must observe only its own socket.
type sqlServerConnector struct {
	*mssql.Connector
	keepAlive time.Duration
}

func (c sqlServerConnector) Connect(ctx context.Context) (driver.Conn, error) {
	// Keep the driver's DNS resolution, dial deadline and keepalive settings.
	d := &loginDialer{Dialer: net.Dialer{KeepAlive: c.keepAlive}}
	session := *c.Connector
	session.Dialer = d
	conn, err := session.Connect(ctx)
	return conn, d.restore(err)
}

type loginDialer struct {
	net.Dialer
	failure atomic.Pointer[error]
}

// Restore only a cause actually observed by this dialer and flattened by
// the driver. In particular, never guess from a localized diagnostic.
func (d *loginDialer) restore(err error) error {
	cause := d.failure.Load()
	if err == nil || cause == nil || !strings.HasPrefix(err.Error(), "TLS Handshake failed: ") {
		return err
	}
	if prefix, ok := strings.CutSuffix(err.Error(), (*cause).Error()); ok {
		return fmt.Errorf("%s%w", prefix, *cause)
	}
	return err
}

func (d *loginDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	socket, err := d.Dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return loginSocket{socket, d}, nil
}

type loginSocket struct {
	net.Conn
	dialer *loginDialer
}

func (s loginSocket) record(n int, err error) (int, error) {
	if err != nil {
		cause := err
		s.dialer.failure.CompareAndSwap(nil, &cause)
	}
	return n, err
}

func (s loginSocket) Read(b []byte) (int, error)  { return s.record(s.Conn.Read(b)) }
func (s loginSocket) Write(b []byte) (int, error) { return s.record(s.Conn.Write(b)) }
