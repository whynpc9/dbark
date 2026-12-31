//go:build dm8

package dm8

import (
	"context"
	"crypto/tls"
	"database/sql/driver"
	"net"
	"os"
	"sync"
	"time"

	"gitee.com/chunanyong/dm"
)

// v1.8.23's cancellation watcher frees statements concurrently with Exec.
// Interrupt only the network connection. Leave statement cleanup to the
// goroutine making the request. A lost connection never proves rollback.
type connector struct{ endpoint }

func (d connector) Driver() driver.Driver { return new(dm.DmDriver) }

// The vendor dial hook is process-wide and the driver discards the dial
// context. Serialize only connection creation, never statements or commits.
var dialMu sync.Mutex

func (d connector) Connect(ctx context.Context) (driver.Conn, error) {
	dialMu.Lock()
	defer dialMu.Unlock()
	var socket net.Conn
	dm.RegisterDialContext("dbark_probe", func(_ context.Context, addr string) (net.Conn, error) {
		if addr != d.address || socket != nil {
			return nil, errSession
		}
		dial := net.Dialer{Timeout: 5 * time.Second}
		raw, err := dial.DialContext(ctx, "tcp", addr)
		if err != nil {
			return nil, err
		}
		socket = raw
		if d.gateway != nil {
			// Establish the verified tunnel before sending any DM login bytes.
			secure := tls.Client(bounded{raw}, d.gateway)
			if err := secure.HandshakeContext(ctx); err != nil {
				raw.Close()
				return nil, err
			}
			return secure, nil
		}
		return bounded{raw}, nil
	})
	defer dm.RegisterDialContext("dbark_probe", func(context.Context, string) (net.Conn, error) { return nil, errSession })
	// Handshake writes negotiated settings back into the vendor connector.
	// Sharing one with an active session races its next network read.
	vendor, err := new(dm.DmDriver).OpenConnector("dm://" + d.user + ":" + d.password + "@" + d.address + options + os.DevNull)
	if err != nil {
		return nil, errDSN
	}
	raw, err := vendor.Connect(context.WithoutCancel(ctx))
	if err != nil {
		if socket != nil {
			socket.Close()
		}
		return nil, err
	}
	conn, ok := raw.(*dm.DmConnection)
	if !ok || conn == nil || socket == nil {
		if socket != nil {
			socket.Close()
		}
		return nil, errSession
	}
	return &connection{conn, socket}, nil
}

// Bound a silent endpoint even during handshake, row iteration and COMMIT,
// where database/sql does not pass a per-operation context.
type bounded struct{ net.Conn }

func (c bounded) Read(b []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c bounded) Write(b []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

type connection struct {
	*dm.DmConnection
	socket net.Conn
}

func (c *connection) watch(ctx context.Context) func() bool {
	if ctx.Err() != nil {
		// Do not race a new write against an already-cancelled context.
		c.socket.Close()
	}
	return context.AfterFunc(ctx, func() { c.socket.Close() })
}

func (c *connection) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	defer c.watch(ctx)()
	return c.DmConnection.BeginTx(context.WithoutCancel(ctx), opts)
}

func (c *connection) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	defer c.watch(ctx)()
	return c.DmConnection.ExecContext(context.WithoutCancel(ctx), q, args)
}

func (c *connection) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	defer c.watch(ctx)()
	return c.DmConnection.QueryContext(context.WithoutCancel(ctx), q, args)
}

func (c *connection) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	defer c.watch(ctx)()
	stmt, err := c.DmConnection.PrepareContext(context.WithoutCancel(ctx), q)
	if err != nil {
		return nil, err
	}
	return &statement{stmt.(*dm.DmStatement), c}, nil
}

type statement struct {
	*dm.DmStatement
	conn *connection
}

func (s *statement) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	defer s.conn.watch(ctx)()
	return s.DmStatement.ExecContext(context.WithoutCancel(ctx), args)
}

func (s *statement) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	defer s.conn.watch(ctx)()
	return s.DmStatement.QueryContext(context.WithoutCancel(ctx), args)
}
