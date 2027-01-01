//go:build kingbasees

// Package kingbase implements the transactional pg-mode KingbaseES target.
// No administrative connection or destructive schema operation is needed.
package kingbase

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/dbtls"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/kbdriver"
	"github.com/whynpc9/dbark/internal/verify"
)

type endpoint struct {
	address, user, database, password, caFile string
}

func parse(dsn, namespace, caFile string) (endpoint, error) {
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "kingbase" || u.Hostname() == "" || strings.ContainsAny(u.Hostname(), ",/\\%") ||
		len(u.Path) < 2 || strings.Contains(u.Path[1:], "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(dsn, "#") ||
		u.User.Username() != namespace || !plan.KingbaseNamespace(namespace) {
		return endpoint{}, target.ErrDSN
	}
	password, ok := u.User.Password()
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 || !ok || password == "" || strings.ContainsAny(u.Path+password+caFile, "\x00\r\n") {
		return endpoint{}, target.ErrDSN
	}
	if _, err := dbtls.Client(u.Hostname(), caFile); err != nil {
		return endpoint{}, target.ErrDSN
	}
	return endpoint{u.Host, namespace, u.Path[1:], password, caFile}, nil
}

type session struct {
	*sql.Conn
	id         load.DestinationID
	scope, pid int64
	warned     atomic.Bool
}

func (s *session) clean() error {
	if s.warned.Load() {
		return target.ErrIncomplete
	}
	return nil
}

// Gokb mutates connector options on Connect. Each physical session has
// its own connector, is leased once and is retired even after rollback.
func (e endpoint) pin(ctx context.Context, version string) (*session, error) {
	d, err := kbdriver.Connect(e.address, e.user, e.database, e.password, e.caFile, "dbark")
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(d)
	db.SetMaxIdleConns(0)
	defer db.Close()
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	s := &session{Conn: c}
	if err = s.initialize(ctx, e, version); err != nil {
		c.Close()
		return nil, err
	}
	return s, nil
}

func (s *session) initialize(ctx context.Context, e endpoint, version string) error {
	// In pg mode this compatibility option is absent from pg_settings.
	// Reading it emits 55P02 on V009R002C012. Isolate this one SHOW before
	// enabling the warning latch, then check the native expression as well.
	var empty string
	if err := s.QueryRowContext(ctx, "SHOW ora_input_emptystr_isnull").Scan(&empty); err != nil {
		return err
	}
	if empty != "off" {
		return load.ErrConflict
	}
	if err := s.Raw(func(raw any) error { kbdriver.WatchWarnings(raw, &s.warned); return nil }); err != nil {
		return err
	}
	// Full scans and receipt claims can outlive the disposable probe's
	// statement timeout. Keep the DBA's limits and the caller's context.
	for _, q := range []string{"SET search_path=pg_catalog", "SET standard_conforming_strings=on", "SET TIME ZONE 'UTC'", "SET DateStyle='ISO, YMD'", "SET default_transaction_isolation='read committed'", "SET row_security=off"} {
		if _, err := s.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	var ok bool
	var cluster, dbOID, roleOID string
	// KES pg mode can report off while ignoring an incompatible role or
	// database default. Reject conflicting defaults as well as live drift.
	err := s.QueryRowContext(ctx, `SELECT pg_backend_pid(),n.oid::bigint,sys.system_identifier::text,d.oid::text,r.oid::text,
 version()=$1 AND current_database()=$2 AND current_user=$3 AND session_user=current_user
 AND current_setting('database_mode')='pg'
 AND '' IS NOT NULL AND length('')=0 AND current_setting('max_identifier_length')='63'
 AND NOT EXISTS (SELECT 1 FROM pg_db_role_setting opt CROSS JOIN LATERAL unnest(opt.setconfig) AS opts(v)
   WHERE opt.setrole IN (0,r.oid) AND opt.setdatabase IN (0,d.oid)
   AND lower(split_part(v,'=',1))='ora_input_emptystr_isnull' AND lower(split_part(v,'=',2)) NOT IN ('off','false','0'))
 AND current_setting('search_path')='pg_catalog' AND current_setting('DateStyle')='ISO, YMD' AND current_setting('TimeZone')='UTC'
 AND current_setting('server_encoding')='UTF8' AND current_setting('client_encoding')='UTF8'
 AND current_setting('row_security')='off' AND current_setting('standard_conforming_strings')='on'
 AND NOT pg_is_in_recovery() AND current_setting('transaction_read_only')='off'
 AND current_setting('transaction_isolation')='read committed'
 AND NOT r.rolsuper AND NOT r.rolcreaterole AND NOT r.rolcreatedb AND NOT r.rolbypassrls
 AND n.nspowner=r.oid AND n.nspacl IS NULL AND has_schema_privilege(n.oid,'USAGE,CREATE')
 AND EXISTS(SELECT 1 FROM pg_stat_ssl WHERE pid=pg_backend_pid() AND ssl AND version IN ('TLSv1.2','TLSv1.3'))
 FROM pg_namespace n JOIN pg_roles r ON r.rolname=current_user
 JOIN pg_database d ON d.datname=current_database() CROSS JOIN pg_control_system() sys
 WHERE n.nspname=current_user`, version, e.database, e.user).Scan(&s.pid, &s.scope, &cluster, &dbOID, &roleOID, &ok)
	if err != nil {
		return err
	}
	if !ok || s.pid <= 0 || s.scope <= 0 || s.scope > 1<<31-1 || cluster == "" {
		return load.ErrConflict
	}
	s.id.Namespace = e.user
	s.id.TargetIdentity, err = artifact.Hash([]string{"kingbasees", version, cluster, dbOID, e.database})
	if err != nil {
		return err
	}
	s.id.NamespaceKey, err = artifact.Hash([]string{s.id.TargetIdentity, e.user, roleOID, strconv.FormatInt(s.scope, 10)})
	return errors.Join(err, s.clean())
}

type migration struct {
	plan   plan.Plan
	sealed capture.Manifest
	endpoint
	control            *session
	version, profileID string
	typed, structured  bool
	guardMu            sync.Mutex
	lost               atomic.Bool
	binding            load.Binding
}

func open(ctx context.Context, c config.Target, r profile.Report, guarded bool) (*migration, error) {
	info, ok := debug.ReadBuildInfo()
	env := r.Profile.Environment
	if c.Kind != "kingbasees" || !ok || !profile.KingbaseDriver.Linked(info) || !plan.KingbaseVerified(r) ||
		env.OS != runtime.GOOS || env.Arch != runtime.GOARCH || env.Toolchain != runtime.Version() ||
		!slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool { return s.Key == "CGO_ENABLED" && s.Value == "0" }) {
		return nil, artifact.ErrInvalid
	}
	dsn, err := c.Resolve()
	if err != nil {
		return nil, err
	}
	e, err := parse(dsn, c.Namespace, c.CAFile)
	if err != nil {
		return nil, err
	}
	s, err := e.controller().pin(ctx, env.ProductVersion)
	if err != nil {
		return nil, err
	}
	m := &migration{typed: plan.KingbaseTypesVerified(r), structured: plan.KingbaseStructureVerified(r), endpoint: e, control: s, version: env.ProductVersion, profileID: r.Profile.ID}
	if guarded {
		for _, key := range []int{1, 2} {
			var locked bool
			if err := s.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1::int,$2::int)", s.scope, key).Scan(&locked); err != nil || !locked {
				s.Close()
				return nil, errors.Join(load.ErrConflict, err)
			}
		}
		if err := m.Check(ctx); err != nil {
			s.Close()
			return nil, err
		}
	}
	return m, nil
}

func OpenDestination(ctx context.Context, c config.Target, r profile.Report, p plan.Plan) (load.Destination, error) {
	if !plan.IsKingbase(p.Rules) || p.Rules == plan.KingbaseTypesRules && !plan.KingbaseTypesVerified(r) || p.Rules == plan.KingbaseStructureRules && !plan.KingbaseStructureVerified(r) || p.Target.ProfileID != r.Profile.ID || p.Target.Namespace != c.Namespace || !p.Executable {
		return nil, artifact.ErrInvalid
	}
	m, err := open(ctx, c, r, true)
	if err != nil {
		return nil, err
	}
	empty, err := m.empty(ctx, m.control)
	if err != nil || !empty {
		m.Close()
		return nil, errors.Join(load.ErrConflict, err)
	}
	return m, nil
}

func OpenRecovery(ctx context.Context, c config.Target, r profile.Report) (load.Destination, error) {
	return open(ctx, c, r, true)
}
func OpenVerifier(ctx context.Context, c config.Target, r profile.Report) (verify.Target, error) {
	return open(ctx, c, r, true)
}
func OpenObserver(ctx context.Context, c config.Target, r profile.Report) (load.Observer, error) {
	return open(ctx, c, r, false)
}

func (m *migration) ID() load.DestinationID { return m.control.id }
func (m *migration) MaxWorkers() int        { return profile.KingbaseConnections - 1 }
func (m *migration) Close() error           { return m.control.Close() }
func (m *migration) table(name string) string {
	return catalog.QuotePostgres(m.user) + "." + catalog.QuotePostgres(name)
}

func (m *migration) fresh(ctx context.Context, address string) (*session, error) {
	e := m.endpoint
	e.address = address
	s, err := e.pin(ctx, m.version)
	if err != nil {
		return nil, err
	}
	if s.id != m.ID() || s.pid == m.control.pid {
		s.Close()
		return nil, artifact.ErrInvalid
	}
	return s, nil
}

type reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (m *migration) owns(ctx context.Context, q reader) error {
	if m.lost.Load() {
		return load.ErrGuard
	}
	var held bool
	err := q.QueryRowContext(ctx, `SELECT count(*)=2 FROM pg_locks WHERE locktype='advisory' AND mode='ExclusiveLock' AND granted
 AND pid=$1 AND classid::bigint=$2 AND objid IN (1,2) AND objsubid=2 AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`, m.control.pid, m.control.scope).Scan(&held)
	if err != nil {
		return err
	}
	if !held {
		m.lost.Store(true)
		return load.ErrGuard
	}
	return nil
}

func (m *migration) Check(ctx context.Context) error {
	// Workers and the lock watcher share one pinned controller. Hold
	// the guard through Scan and Close so another query cannot consume
	// Gokb's pending response. Each writer still has its own connection.
	m.guardMu.Lock()
	defer m.guardMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := errors.Join(m.owns(ctx, m.control), m.control.clean()); err != nil {
		m.lost.Store(true)
		return errors.Join(load.ErrGuard, err)
	}
	return nil
}

// Outstanding row transactions retain a shared transaction lock even if
// the old controller dies. DDL may start only past this nonblocking barrier.
func (m *migration) barrier(ctx context.Context, tx *sql.Tx) error {
	var ok bool
	if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock($1::int,3)", m.control.scope).Scan(&ok); err != nil || !ok {
		return errors.Join(load.ErrGuard, err)
	}
	return m.owns(ctx, tx)
}

func (m *migration) Quiescent(ctx context.Context) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return m.barrier(ctx, tx)
}
