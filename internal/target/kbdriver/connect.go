//go:build kingbasees

// Package kbdriver shares the locked single-host Gokb connector between
// the disposable probe and the migration adapter.
package kbdriver

import (
	"database/sql/driver"
	"net"
	"os"
	"strings"

	"github.com/whynpc9/dbark/internal/target"
)

// Gokb reads process options and panics for some unsupported settings.
// Do not inherit alternate routing, search paths or TLS policy.
func Environment() error {
	for _, pair := range os.Environ() {
		k, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(k, "KINGBASE_") && k != "KINGBASE_DSN" || k == "KCITZ" || k == "KCIGEQO" {
			return target.ErrDSN
		}
	}
	return nil
}

func Quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func Connect(address, user, database, password, caFile, application string) (driver.Connector, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || Environment() != nil || strings.ContainsAny(host, ",/") || strings.ContainsAny(address+user+database+password+caFile+application, "\x00\r\n") {
		return nil, target.ErrDSN
	}
	dsn := "host=" + Quote(host) + " port=" + Quote(port) + " user=" + Quote(user) + " dbname=" + Quote(database) + " password=" + Quote(password) +
		" sslmode=verify-full connect_timeout=5 application_name=" + Quote(application)
	if caFile != "" {
		dsn += " sslrootcert=" + Quote(caFile)
	}
	return connector(dsn)
}
