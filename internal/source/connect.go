// Package source owns the drivers, secure connection setup and row lifetime.
package source

import (
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/stdlib"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

var errDSN = errors.New("expected a single-host source URL with password authentication and verified TLS")

// IsCertificateError identifies a failed peer certificate check without
// exposing the driver's error (which can include connection details).
func IsCertificateError(kind string, err error) bool {
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return true
	}
	// go-mssqldb v1.12.0 uses %v for encrypt=true handshakes. Match only
	// the flattened verification error, not arbitrary TLS or login failures.
	if kind == SQLServer {
		for ; err != nil; err = errors.Unwrap(err) {
			if strings.HasPrefix(err.Error(), "TLS Handshake failed: tls: failed to verify certificate: ") {
				return true
			}
		}
	}
	return false
}

// Open builds a connector without dialing. Accept a small URL subset so that
// a DSN cannot enable driver logging, alternate hosts, arbitrary session
// settings, password changes or plaintext fallbacks.
func Open(kind, dsn, caFile string) (*sql.DB, error) {
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() == "" || u.User.Username() == "" || u.Fragment != "" ||
		strings.ContainsAny(u.Hostname(), ",/\\") {
		return nil, errDSN
	}
	if password, ok := u.User.Password(); !ok || password == "" {
		return nil, errDSN
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, errDSN
	}
	for _, values := range q {
		if len(values) != 1 {
			return nil, errDSN
		}
	}
	tc := &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	if caFile != "" {
		f, err := os.Open(caFile)
		if err != nil {
			return nil, errors.New("cannot open trust root")
		}
		defer f.Close()
		const maxTrustBundle = 1 << 20
		root, err := io.ReadAll(io.LimitReader(f, maxTrustBundle+1))
		tc.RootCAs = x509.NewCertPool()
		if err != nil || len(root) > maxTrustBundle || !tc.RootCAs.AppendCertsFromPEM(root) {
			return nil, errors.New("cannot load trust root")
		}
	}

	switch kind {
	case Postgres:
		if (u.Scheme != "postgres" && u.Scheme != Postgres) || len(u.Path) < 2 || strings.Contains(u.Path[1:], "/") ||
			(len(q) != 0 && (len(q) != 1 || q.Get("sslmode") != "verify-full")) {
			return nil, errDSN
		}
		u.RawQuery = "sslmode=verify-full&sslcertmode=disable"
		cfg, err := pgx.ParseConfig(u.String())
		if err != nil || cfg.Host != u.Hostname() {
			return nil, errDSN
		}
		cfg.TLSConfig, cfg.Fallbacks = tc, nil
		cfg.ConnectTimeout = 10 * time.Second
		cfg.RequireAuth = "scram-sha-256,md5,password"
		cfg.RuntimeParams = map[string]string{
			"application_name": "dbark", "client_encoding": "UTF8",
			"TimeZone": "UTC", "DateStyle": "ISO, YMD",
			"search_path": "pg_catalog", "default_transaction_read_only": "on",
		}
		// The default deadline handler can abandon the client's socket while
		// a long statement is still running. Request cancellation server-side.
		cfg.BuildContextWatcherHandler = func(c *pgconn.PgConn) ctxwatch.Handler {
			return &pgconn.CancelRequestContextWatcherHandler{Conn: c, DeadlineDelay: 2 * time.Second}
		}
		return sql.OpenDB(stdlib.GetConnector(*cfg)), nil
	case SQLServer:
		if u.Scheme != SQLServer || u.Path != "" || q.Get("database") == "" {
			return nil, errDSN
		}
		for k := range q {
			if k != "database" && !(k == "encrypt" && q.Get(k) == "true") &&
				!(k == "TrustServerCertificate" && q.Get(k) == "false") {
				return nil, errDSN
			}
		}
		q.Set("encrypt", "true")
		u.RawQuery = q.Encode()
		cfg, err := msdsn.Parse(u.String())
		if err != nil || cfg.Encryption != msdsn.EncryptionRequired || cfg.TrustServerCertificate {
			return nil, errDSN
		}
		tc.DynamicRecordSizingDisabled = true
		cfg.TLSConfig, cfg.HostInCertificateProvided = tc, true
		cfg.AppName, cfg.DisableRetry = "dbark", true
		cfg.DialTimeout, cfg.ConnTimeout = 10*time.Second, 15*time.Second
		cfg.Encoding.GuidConversion = true
		return sql.OpenDB(mssql.NewConnectorConfig(cfg)), nil
	default:
		return nil, errDSN
	}
}
