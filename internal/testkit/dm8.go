//go:build dm8

package testkit

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/faultproxy"
)

// The image is provided separately by the operator. Never use production
// credentials for fault injection, invalid logins, or DDL tests.
type DM8 struct {
	Database
	probePassword string
	programs      [2]string // sandbox and business passwords
}

func StartDM8(t testing.TB) DM8 {
	t.Helper()
	if os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-dm8 with an authorized DM8 image")
	}
	image := os.Getenv("DBARK_TEST_DM8_IMAGE")
	if image == "" {
		image = "dm8_single:dm8_20241022_rev244896_x86_rh6_64"
	}
	db := DM8{Database: Database{Kind: "dm8", Password: "Db7" + rand.Text()}, probePassword: "Db8" + rand.Text(),
		programs: [2]string{"Db6" + rand.Text(), "Db5" + rand.Text()}}
	id, err := docker(t.Context(), time.Minute, []string{"SYSDBA_PWD=" + db.Password, "DM_USER_PWD=Db9" + rand.Text()}, "",
		"run", "--pull=never", "--rm", "--detach", "--publish", "127.0.0.1::5236",
		"--env", "SYSDBA_PWD", "--env", "DM_USER_PWD", "--env", "UNICODE_FLAG=1", "--env", "PAGE_SIZE=16",
		"--env", "BUFFER=256", "--env", "LOG_SIZE=256", image)
	if err != nil {
		t.Fatalf("start disposable DM8: %v", err)
	}
	db.id = id
	t.Cleanup(func() {
		if _, err := docker(context.Background(), 30*time.Second, nil, "", "rm", "-f", "-v", id); err != nil {
			t.Errorf("remove DM8: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	for {
		addr, err := docker(ctx, 10*time.Second, nil, "", "port", id, "5236/tcp")
		if err == nil && db.admin(ctx, "SELECT 'DBARK_' || 'READY' FROM DUAL;", "DBARK_READY") {
			a, err := netip.ParseAddrPort(addr)
			if err != nil || a.Addr() != netip.MustParseAddr("127.0.0.1") || a.Port() == 0 {
				t.Fatal("invalid DM8 loopback binding")
			}
			db.Address = addr
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("DM8 did not become ready; check image version and license")
		case <-time.After(time.Second):
		}
	}
	db.Admin(t, `CREATE USER DBARK_PROBE IDENTIFIED BY "`+db.probePassword+`";
GRANT CREATE SESSION, CREATE TABLE, CREATE INDEX, CREATE SEQUENCE, CREATE VIEW TO DBARK_PROBE;
GRANT SELECT ON V$INSTANCE TO DBARK_PROBE;
GRANT SELECT ON V$DM_INI TO DBARK_PROBE;
GRANT SELECT ON V$SESSIONS TO DBARK_PROBE;
GRANT SELECT ON V$TRXWAIT TO DBARK_PROBE;
GRANT SELECT ON V$TRX TO DBARK_PROBE;`)
	return db
}

func (db DM8) URL() string {
	u := url.URL{Scheme: "dm", Host: db.Address, User: url.UserPassword("DBARK_PROBE", db.probePassword)}
	return u.String()
}

// PreparePrograms does what an administrator must do once before the program
// checks: a sandbox account, a stand-in for business data, and one grant.
func (db DM8) PreparePrograms(t testing.TB) {
	t.Helper()
	db.Admin(t, `GRANT SELECT ON V$IFUN TO DBARK_PROBE;
CREATE USER DBARK_SANDBOX IDENTIFIED BY "`+db.programs[0]+`";
GRANT CREATE SESSION, CREATE TABLE, CREATE VIEW, CREATE PROCEDURE, CREATE TRIGGER TO DBARK_SANDBOX;
CREATE USER DBARK_BUSINESS IDENTIFIED BY "`+db.programs[1]+`";
GRANT CREATE SESSION, CREATE TABLE TO DBARK_BUSINESS;
CREATE TABLE DBARK_BUSINESS.DBARK_WITNESS (ID INT PRIMARY KEY, V INT);
INSERT INTO DBARK_BUSINESS.DBARK_WITNESS VALUES (1,1);
COMMIT;`)
}

// ProgramURLs reach the same endpoint as dsn, directly or by its gateway.
func (db DM8) ProgramURLs(dsn string) (sandbox, business string) {
	u, _ := url.Parse(dsn)
	u.User = url.UserPassword("DBARK_SANDBOX", db.programs[0])
	sandbox = u.String()
	u.User = url.UserPassword("DBARK_BUSINESS", db.programs[1])
	return sandbox, u.String()
}

func (db DM8) Admin(t testing.TB, sql string) {
	t.Helper()
	if !db.admin(t.Context(), sql+"\nSELECT 'DBARK_' || 'OK' FROM DUAL;", "DBARK_OK") {
		t.Fatal("DM8 fixture SQL failed")
	}
}

func (db DM8) admin(ctx context.Context, sql, token string) bool {
	script := "CONN SYSDBA/\"" + db.Password + "\"@localhost\nSET ECHO OFF\n" + sql + "\nEXIT\n"
	out, err := docker(ctx, 15*time.Second, nil, script, "exec", "-i", "-w", "/opt/dmdbms/bin", "-e", "LD_LIBRARY_PATH=/opt/dmdbms/bin", db.id, "/opt/dmdbms/bin/disql", "/nolog")
	// disql can exit zero after a statement error. Never log its output.
	return err == nil && !strings.Contains(out, "[-") && strings.Contains(out, token)
}

// Gateway terminates verified TLS on the same test host as the disposable
// database. Its backend is the published loopback port, never a remote DB.
func (db DM8) Gateway(t testing.TB) (dsn, root string) {
	t.Helper()
	return db.gateway(t, func() string { return db.Address })
}

// GatewayWithProxy routes just the next connection through the disposable
// relay. A pinned controller can lose a reply while scan sessions stay live.
func (db DM8) GatewayWithProxy(t testing.TB, proxy *faultproxy.Proxy) (dsn, root string, routeNext func()) {
	t.Helper()
	var next atomic.Bool
	dsn, root = db.gateway(t, func() string {
		if next.Swap(false) {
			return proxy.Address()
		}
		return db.Address
	})
	return dsn, root, func() { next.Store(true) }
}

func (db DM8) gateway(t testing.TB, backend func() string) (dsn, root string) {
	t.Helper()
	ca, env := fixtureTLS(t)
	cert, err := tls.X509KeyPair([]byte(strings.TrimPrefix(env[0], "DBARK_CERT=")), []byte(strings.TrimPrefix(env[1], "DBARK_KEY=")))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp4", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	ctx := t.Context()
	workers.Go(func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			workers.Go(func() {
				defer client.Close()
				if client.(*tls.Conn).HandshakeContext(ctx) != nil {
					return
				}
				upstream, err := net.DialTimeout("tcp", backend(), 5*time.Second)
				if err != nil {
					return
				}
				defer upstream.Close()
				closePair := func() { client.Close(); upstream.Close() }
				stop := context.AfterFunc(ctx, closePair)
				defer stop()
				workers.Go(func() { defer closePair(); _, _ = io.Copy(client, upstream) })
				_, _ = io.Copy(upstream, client)
			})
		}
	})
	t.Cleanup(func() { ln.Close(); workers.Wait() })
	u, _ := url.Parse(db.URL())
	u.Scheme, u.Host = "dm+tls", ln.Addr().String()
	return u.String(), ca
}

// AssertSQL evaluates a fixed test predicate through the native client.
// The marker is assembled by the server so a command echo cannot pass it.
func (db DM8) AssertSQL(t testing.TB, predicate string) {
	t.Helper()
	if !db.admin(t.Context(), "SELECT 'DBARK_' || 'MATCH' FROM DUAL WHERE "+predicate+";", "DBARK_MATCH") {
		t.Fatal("DM8 native readback did not satisfy the expected predicate")
	}
}

// WaitSQL observes a transient database event using the independent client.
// It only succeeds when the server itself returns the marker.
func (db DM8) WaitSQL(t testing.TB, predicate string, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	for !db.admin(ctx, "SELECT 'DBARK_' || 'MATCH' FROM DUAL WHERE "+predicate+";", "DBARK_MATCH") {
		select {
		case <-ctx.Done():
			t.Fatal("DM8 native client did not observe the expected event")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
