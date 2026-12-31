//go:build kingbasees

package sqlprobe

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"net"
	"os"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
)

var KingbaseDriver = profile.Driver{
	Module: "kingbase.com/gokb", Version: "v0.0.0-kes.9.4.19.4",
	SHA256: "4dc11d4a114737e83554acb8efba3cf71067d93aab0cd601693cb77e1a06eee6",
	Sum:    "h1:dnk5Blc98QxHRBz47PRbqeSTRnWja67Mk3Jddw/IJOg=",
}

type kingbase struct{ endpoint }

func Kingbase(ctx context.Context, dsn, caFile string, n int) (*profile.Report, bool, error) {
	e, err := parse(dsn, "kingbase", caFile)
	if err != nil {
		return nil, false, err
	}
	// Gokb also reads process options and panics for some unsupported
	// environment settings. Never inherit alternate routing or TLS policy.
	for _, pair := range os.Environ() {
		k, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(k, "KINGBASE_") && k != "KINGBASE_DSN" || k == "KCITZ" || k == "KCIGEQO" {
			return nil, false, target.ErrDSN
		}
	}
	return run(ctx, "kingbasees", KingbaseDriver, kingbase{e}, e.address, n)
}

func kbQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func (k kingbase) connect(address string) (driver.Connector, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	dsn := "host=" + host + " port=" + port + " user=dbark_probe dbname=dbark_probe password=" + kbQuote(k.password) +
		" sslmode=verify-full connect_timeout=5 application_name=dbark_probe"
	if k.caFile != "" {
		dsn += " sslrootcert=" + kbQuote(k.caFile)
	}
	return connector(dsn)
}

var kbVersion = regexp.MustCompile(`^KingbaseES V[0-9]+R[0-9]+C[0-9]+(B[0-9]+)?$`)

func (k kingbase) initialize(ctx context.Context, s *session) error {
	// Capture the actual mode and empty-string policy before deciding if
	// the PostgreSQL-compatible catalog queries can safely be used.
	var mode, empty, version string
	for _, item := range []struct {
		q    string
		dest *string
	}{
		{"SELECT version()", &version}, {"SHOW database_mode", &mode}, {"SHOW ora_input_emptystr_isnull", &empty},
	} {
		if err := s.QueryRowContext(ctx, item.q).Scan(item.dest); err != nil {
			return err
		}
	}
	if !kbVersion.MatchString(version) {
		return errSession
	}
	s.version = version
	switch mode {
	case "pg", "oracle", "mysql", "sqlserver":
		s.mode = mode
	default:
		return errSession
	}
	if empty != "on" && empty != "off" {
		return errSession
	}
	s.settings = map[string]string{"ora_input_emptystr_isnull": empty, "driver": "Gokb V009R004C019B0004, single endpoint, explicit writable primary check", "tls": "verify-full"}
	if mode != "pg" || empty != "off" {
		return errSession
	}
	for _, stmt := range []string{"SET search_path=dbark_probe", "SET TIME ZONE 'UTC'", "SET default_transaction_isolation='read committed'", "SET statement_timeout=12000"} {
		if _, err := s.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	var ok bool
	err := s.QueryRowContext(ctx, `SELECT pg_backend_pid(),n.oid::bigint,
		current_user='dbark_probe' AND current_database()='dbark_probe' AND current_schema='dbark_probe'
		AND NOT r.rolsuper AND NOT r.rolcreaterole AND NOT r.rolcreatedb AND n.nspowner=r.oid
		AND NOT pg_is_in_recovery() AND current_setting('transaction_read_only')='off'
		AND current_setting('transaction_isolation')='read committed'
		AND current_setting('server_encoding')='UTF8' AND current_setting('client_encoding')='UTF8'
		AND current_setting('TimeZone')='UTC' AND current_setting('statement_timeout')='12s'
		AND current_setting('database_mode')='pg' AND current_setting('ora_input_emptystr_isnull')='off'
		AND '' IS NOT NULL AND length('')=0 AND EXISTS(SELECT 1 FROM pg_stat_ssl WHERE pid=pg_backend_pid() AND ssl AND version IN ('TLSv1.2','TLSv1.3'))
		FROM pg_namespace n JOIN pg_roles r ON r.rolname=current_user WHERE n.nspname=current_schema`).Scan(&s.sid, &s.scope, &ok)
	if err != nil {
		return err
	}
	if !ok || s.scope > 2147483647 {
		return errSession
	}
	s.settings["encoding"] = "UTF8"
	s.settings["session_timezone"] = "UTC"
	s.settings["isolation"] = "read committed"
	s.settings["copy"] = "disabled"
	s.settings["binary_binding"] = "hex text with decode for bytea, direct nonempty large binary"
	return nil
}

func (kingbase) guard(ctx context.Context, s *session, id int, op lockOp) (bool, error) {
	query := [...]string{
		"SELECT pg_try_advisory_lock($1::int,$2::int)",
		"SELECT pg_advisory_unlock($1::int,$2::int)",
		`SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND mode='ExclusiveLock' AND granted
			AND pid=pg_backend_pid() AND classid::bigint=$1 AND objid::bigint=$2 AND objsubid=2)`,
	}[op]
	var ok bool
	err := s.QueryRowContext(ctx, query, s.scope, id).Scan(&ok)
	return ok, err
}

func (kingbase) unique(err error) bool   { return sqlState(err) == "23505" }
func (kingbase) deadlock(err error) bool { return sqlState(err) == "40P01" }

func (kingbase) warnings(c *sql.Conn) (func(context.Context, *sql.Tx) error, error) {
	var warned atomic.Bool
	err := c.Raw(func(raw any) error { watchWarnings(raw, &warned); return nil })
	return func(context.Context, *sql.Tx) error {
		if warned.Load() {
			return target.ErrIncomplete
		}
		return nil
	}, err
}

func (kingbase) queries() queries {
	return queries{
		warningSQL:  "DO $$ BEGIN RAISE WARNING 'probe'; END $$",
		binaryParam: "decode(?,'hex')", binaryArg: func(b []byte) any { return hex.EncodeToString(b) },
		numbered: true,
		empty: `SELECT count(*) FROM pg_depend d JOIN pg_namespace n ON d.refobjid=n.oid
			WHERE n.nspname=current_schema AND d.refclassid='pg_namespace'::regclass`,
		tableID: `SELECT c.oid::bigint FROM pg_class c JOIN pg_namespace n ON c.relnamespace=n.oid
			JOIN pg_attribute a ON a.attrelid=c.oid WHERE n.nspname=current_schema AND c.relname=$1 AND c.relkind='r'
			AND c.relnatts=1 AND a.attnum=1 AND a.attname='id' AND a.atttypid='int4'::regtype AND a.attnotnull`,
		txnID: "SELECT pg_backend_pid(),txid_current()",
		wait: `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND usename=current_user
			AND pid=$1 AND $2::int=ANY(pg_blocking_pids(pid)) AND wait_event_type='Lock'`,
		active:     "SELECT count(*) FROM pg_stat_activity WHERE pid=$1 AND backend_xid::text::bigint=mod($2::bigint,4294967296)",
		values:     `local_ts timestamp(6),bits bytea,guid bytea,large_bin bytea,large_text text`,
		readValues: `amount::text,txt,to_char(local_ts,'YYYY-MM-DD HH24:MI:SS.US'),offset_minutes,upper(encode(bits,'hex')),upper(encode(guid,'hex'))`,
		series:     "SELECT n FROM generate_series(1,4097) AS g(n) ORDER BY n",
		lockMethod: "pg_try_advisory_lock(schema OID, 1 or 2), verified via pg_locks",
		waitView:   "pg_blocking_pids on the competing backend",
		route:      "writable primary, pg_is_in_recovery=false, transaction_read_only=off",
	}
}
