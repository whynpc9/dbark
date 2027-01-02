//go:build kingbasees

package testkit

import (
	"net/netip"
	"testing"
	"time"
)

// StartKingbasePrimary reserves a second loopback port in this disposable
// container. Take the backup only after there is a real ledger to replay.
func StartKingbasePrimary(t testing.TB) SQLTarget {
	t.Helper()
	return startSQLTarget(t, "kingbasees", "pg", true)
}

// StaleStandby starts a physical backup in recovery with no WAL feed.
// It has the same system identifier, database, principals and TLS certificate
// as the primary, but cannot see receipts committed after the backup.
func (d SQLTarget) StaleStandby(t testing.TB) SQLTarget {
	t.Helper()
	addr, err := docker(t.Context(), 10*time.Second, nil, "", "port", d.id, "54322/tcp")
	a, parseErr := netip.ParseAddrPort(addr)
	if d.Kind != "kingbasees" || d.standby || err != nil || parseErr != nil || !a.Addr().IsLoopback() || a.Port() == 0 {
		t.Fatal("expected a disposable KingbaseES standby port")
	}
	const start = `set -eu
umask 077
cd /tmp/kb
export PATH=/tmp/kes/bin:$PATH LD_LIBRARY_PATH=/tmp/kes/lib
sys_basebackup -p 54321 -U system -D standby -X stream -c fast
touch standby/standby.signal
sys_ctl -D standby -l /tmp/kb/standby.log -o "-p 54322 -h '*' -c hot_standby=on -c ssl=on -c ssl_cert_file=/tmp/server.pem -c ssl_key_file=/tmp/server.key -c ssl_min_protocol_version=TLSv1.2" -w start
`
	if _, err = docker(t.Context(), 2*time.Minute, nil, start, "exec", "-i", d.id, "/bin/sh"); err != nil {
		t.Fatal("cannot start KingbaseES standby", err)
	}
	d.standby = true
	d.Address = addr
	if d.Admin(t, "SELECT pg_is_in_recovery(),current_setting('transaction_read_only');") != "t|on" {
		t.Fatal("expected hot standby")
	}
	return d
}
