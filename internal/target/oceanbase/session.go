//go:build oceanbase

// Package oceanbase implements the direct, strongly consistent MySQL
// tenant route. Every connection is pinned and used once.
package oceanbase

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/url"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/dbtls"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/obdriver"
	"github.com/whynpc9/dbark/internal/verify"
)

const strong = obdriver.Strong

type reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type endpoint struct {
	address, server, namespace, tenant, password, caFile string
}

var tenantName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,62}$`)

func parse(dsn, namespace, caFile string) (endpoint, error) {
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "oceanbase" || !plan.OceanBaseNamespace(namespace) || u.Hostname() == "" || strings.ContainsAny(u.Hostname(), ",/\\%") ||
		u.Path != "/"+namespace || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(dsn, "#") {
		return endpoint{}, target.ErrDSN
	}
	user, tenant, ok := strings.Cut(u.User.Username(), "@")
	password, hasPassword := u.User.Password()
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if !ok || user != namespace || !tenantName.MatchString(tenant) || strings.EqualFold(tenant, "sys") ||
		err != nil || port == 0 || !hasPassword || password == "" || strings.ContainsAny(password+caFile, "\x00\r\n") {
		return endpoint{}, target.ErrDSN
	}
	return endpoint{u.Host, u.Hostname(), namespace, tenant, password, caFile}, nil
}

type session struct {
	*sql.Conn
	id          load.DestinationID
	sid, tenant int64
}

func (e endpoint) pin(ctx context.Context, env profile.Environment) (*session, error) {
	tc, err := dbtls.Client(e.server, e.caFile)
	if err != nil {
		return nil, target.ErrDSN
	}
	connector, err := mysql.NewConnector(obdriver.Config(e.address, e.namespace+"@"+e.tenant, e.password, e.namespace, tc))
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)
	db.SetMaxIdleConns(0)
	defer db.Close()
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	id, err := obdriver.Initialize(ctx, c, e.namespace, e.tenant, e.namespace)
	id.Settings = maps.Clone(id.Settings)
	if err == nil {
		id.Settings["write_strategy"] = env.Settings["write_strategy"]
	}
	if err != nil || id.Version != env.ProductVersion || id.Mode != env.Mode || !maps.Equal(id.Settings, env.Settings) {
		c.Close()
		return nil, errors.Join(load.ErrConflict, err)
	}
	s := &session{Conn: c, sid: id.SID, tenant: id.Tenant}
	s.id.Namespace = e.namespace
	s.id.TargetIdentity, err = artifact.Hash([]string{"oceanbase_mysql", id.Version, id.Server, e.tenant, strconv.FormatInt(id.Tenant, 10)})
	if err == nil {
		s.id.NamespaceKey, err = artifact.Hash([]string{s.id.TargetIdentity, e.namespace, strconv.FormatInt(id.Database, 10)})
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return s, nil
}

type migration struct {
	endpoint
	control   *session
	env       profile.Environment
	profileID string
	keys      [2]string
	guardMu   sync.Mutex
	lost      atomic.Bool
	slots     chan int
	binding   load.Binding
	plan      plan.Plan
	sealed    capture.Manifest
}

func open(ctx context.Context, c config.Target, r profile.Report, guarded bool) (*migration, error) {
	info, ok := debug.ReadBuildInfo()
	env := r.Profile.Environment
	if c.Kind != "oceanbase_mysql" || !ok || !profile.OceanBaseDriver.Linked(info) || !plan.OceanBaseVerified(r) ||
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
	s, err := e.controller().pin(ctx, env)
	if err != nil {
		return nil, err
	}
	m := &migration{endpoint: e, control: s, env: env, profileID: r.Profile.ID, slots: make(chan int, profile.OceanBaseConnections-1)}
	for i := 1; i <= m.MaxWorkers(); i++ {
		m.slots <- i
	}
	if guarded {
		for i := range m.keys {
			key := obdriver.Guard(s.tenant, e.namespace, i+1)
			var locked int
			if err := s.QueryRowContext(ctx, "SELECT GET_LOCK(?,0)", key).Scan(&locked); err != nil || locked != 1 {
				m.Close()
				return nil, errors.Join(load.ErrConflict, err)
			}
			m.keys[i] = key
		}
		if err := m.Check(ctx); err != nil {
			m.Close()
			return nil, err
		}
	}
	return m, nil
}

func OpenDestination(ctx context.Context, c config.Target, r profile.Report, p plan.Plan) (load.Destination, error) {
	if !plan.IsOceanBase(p.Rules) || !p.Executable || p.Target.ProfileID != r.Profile.ID || p.Target.Namespace != c.Namespace {
		return nil, artifact.ErrInvalid
	}
	m, err := open(ctx, c, r, true)
	if err != nil {
		return nil, err
	}
	s, err := m.catalog(ctx, m.control)
	if err != nil || len(s) > 0 {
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

func (m *migration) ID() load.DestinationID   { return m.control.id }
func (m *migration) MaxWorkers() int          { return profile.OceanBaseConnections - 1 }
func (m *migration) table(name string) string { return `"` + m.namespace + `"."` + name + `"` }

func (m *migration) fresh(ctx context.Context, address string) (*session, error) {
	e := m.endpoint
	e.address = address
	s, err := e.pin(ctx, m.env)
	if err != nil {
		return nil, err
	}
	if s.id != m.ID() || s.sid == m.control.sid {
		s.Close()
		return nil, artifact.ErrInvalid
	}
	return s, nil
}

func (m *migration) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var err error
	for i := len(m.keys) - 1; i >= 0; i-- {
		if key := m.keys[i]; key != "" {
			var released int
			if e := m.control.QueryRowContext(ctx, "SELECT RELEASE_LOCK(?)", key).Scan(&released); e != nil || released != 1 {
				err = errors.Join(err, load.ErrGuard, e)
			}
		}
	}
	return errors.Join(err, m.control.Close())
}

// IS_USED_LOCK can still report a SESSION_KILLED owner until the server
// finishes asynchronous cleanup. Verify the live session and both locks.
func (m *migration) owns(ctx context.Context, q reader) error {
	if m.lost.Load() {
		return load.ErrGuard
	}
	var ok int
	err := q.QueryRowContext(ctx, strong+`COALESCE(IS_USED_LOCK(?)=? AND IS_USED_LOCK(?)=?
		AND EXISTS (SELECT 1 FROM information_schema.processlist WHERE id=? AND db=DATABASE() AND state IN ('ACTIVE','SLEEP'))
		AND @@ob_read_consistency='STRONG' AND @@read_only=0 AND @@transaction_read_only=0 AND TENANT_ROLE='PRIMARY' AND STATUS='NORMAL',0)
		FROM oceanbase.DBA_OB_TENANTS WHERE TENANT_ID=?`, m.keys[0], m.control.sid, m.keys[1], m.control.sid, m.control.sid, m.control.tenant).Scan(&ok)
	if err != nil {
		return err
	}
	if ok != 1 {
		m.lost.Store(true)
		return load.ErrGuard
	}
	return nil
}

func (m *migration) Check(ctx context.Context) error {
	m.guardMu.Lock()
	defer m.guardMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.owns(ctx, m.control); err != nil {
		m.lost.Store(true)
		return errors.Join(load.ErrGuard, err)
	}
	return nil
}

// LOCK IN SHARE MODE serializes readers on this tenant. Give writers
// independent rows, held from before the claim through COMMIT. A new
// controller has to lock every slot, including an unclaimed transaction.
func (m *migration) barrier(ctx context.Context, tx *sql.Tx) error {
	n := 0
	err := each(ctx, tx, strong+"slot_id FROM "+m.table(workers)+" ORDER BY slot_id FOR UPDATE NOWAIT", func(rows *sql.Rows) error {
		var slot int
		n++
		if err := rows.Scan(&slot); err != nil || slot != n {
			return artifact.ErrInvalid
		}
		return nil
	})
	if err != nil || n != m.MaxWorkers() {
		return errors.Join(load.ErrGuard, err)
	}
	return m.owns(ctx, tx)
}

func (m *migration) Quiescent(ctx context.Context) error {
	if err := m.Check(ctx); err != nil {
		return err
	}
	var count int
	if err := m.control.QueryRowContext(ctx, strong+"COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?", workers).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		return nil // bootstrap has not yet created the slot table
	}
	if m.binding.RunID == "" {
		if err := m.control.QueryRowContext(ctx, strong+"COUNT(*) FROM "+m.table(jobs)).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return nil // no job or slots until registration commits
		}
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return m.barrier(ctx, tx)
}
