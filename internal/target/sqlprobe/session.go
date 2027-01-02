// Package sqlprobe runs the same destructive SQL contract against isolated
// KingbaseES and OceanBase MySQL databases. SQL names come only from this
// package. A blocked or partially initialized session never reaches the DDL.
package sqlprobe

import (
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"errors"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/dbtls"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
)

const sandbox = "dbark_probe"

var (
	tenantName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,62}$`)
	errSession = errors.New("unexpected target session")
	errGuard   = errors.New("session guard not held")
	errValue   = errors.New("target readback mismatch")
)

type endpoint struct {
	address, user, password, tenant, caFile string
	tls                                     *tls.Config
}

func parse(dsn, scheme, caFile string) (endpoint, error) {
	return parseAs(dsn, scheme, caFile, sandbox)
}

func parseAs(dsn, scheme, caFile, account string) (endpoint, error) {
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != scheme || u.Path != "/"+database(scheme, account) || u.RawPath != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(dsn, "#") {
		return endpoint{}, target.ErrDSN
	}
	host, err := netip.ParseAddrPort(u.Host)
	password, ok := u.User.Password()
	if err != nil || host.Addr() != netip.MustParseAddr("127.0.0.1") || host.Port() == 0 ||
		!ok || password == "" || strings.ContainsAny(password+caFile, "\x00\r\n") {
		return endpoint{}, target.ErrDSN
	}
	user, tenant, qualified := strings.Cut(u.User.Username(), "@")
	if user != account || qualified != (scheme == "oceanbase") || (qualified &&
		(!tenantName.MatchString(tenant) || strings.EqualFold(tenant, "sys"))) {
		return endpoint{}, target.ErrDSN
	}
	tc, err := dbtls.Client("127.0.0.1", caFile)
	if err != nil {
		return endpoint{}, target.ErrDSN
	}
	return endpoint{address: host.String(), user: u.User.Username(), password: password, tenant: tenant, caFile: caFile, tls: tc}, nil
}

type identity struct {
	version, mode string
	scope         int64
	settings      map[string]string
}

func (a identity) same(b identity) bool {
	return a.version == b.version && a.mode == b.mode && a.scope == b.scope && maps.Equal(a.settings, b.settings)
}

type session struct {
	*sql.Conn
	sid int64
	identity
}

type lockOp int

const (
	acquire lockOp = iota
	release
	held
)

// Each dialect defines its own server observations. No successful result,
// session state or transaction ID is reused across adapters.
type backend interface {
	connect(address string) (driver.Connector, error)
	initialize(context.Context, *session) error
	guard(context.Context, *session, int, lockOp) (bool, error)
	unique(error) bool
	deadlock(error) bool
	warnings(*sql.Conn) (func(context.Context, *sql.Tx) error, error)
	queries() queries
}

type queries struct {
	warningSQL                          string
	binaryParam                         string
	binaryArg                           func([]byte) any
	numbered                            bool
	empty, tableID, txnID, wait, active string
	values, readValues, series          string
	lockMethod, route, waitView         string
}

// bind is used only for internal SQL templates with no literal '?'.
func (q queries) bind(stmt string) string {
	if !q.numbered {
		return stmt
	}
	var b strings.Builder
	for n := 1; ; n++ {
		head, tail, more := strings.Cut(stmt, "?")
		b.WriteString(head)
		if !more {
			return b.String()
		}
		b.WriteByte('$')
		b.WriteString(strconv.Itoa(n))
		stmt = tail
	}
}

func pin(ctx context.Context, engine backend, address string) (*session, error) {
	// In particular Gokb mutates its connector options on Connect. Give
	// every physical session a fresh connector, never a recycled driver.
	d, err := engine.connect(address)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(d)
	db.SetMaxIdleConns(0)
	defer db.Close() // the leased Conn stays pinned until session.Close
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	s := &session{Conn: c}
	if err = engine.initialize(ctx, s); err != nil || s.sid <= 0 || s.scope <= 0 {
		c.Close()
		return s, errors.Join(err, errSession)
	}
	return s, nil
}

func (f *fixture) fresh(ctx context.Context, address string) (*session, error) {
	if f.guarded {
		if err := f.owns(ctx); err != nil {
			return nil, err
		}
	}
	s, err := pin(ctx, f.engine, address)
	if err != nil {
		return nil, err
	}
	if s.sid == f.control.sid || !s.identity.same(f.control.identity) {
		s.Close()
		return nil, errSession
	}
	return s, nil
}

func (s *session) record(r *profile.Report) {
	e := &r.Profile.Environment
	if s.version != "" {
		e.ProductVersion = s.version
	}
	if s.mode != "" {
		e.Mode = s.mode
	}
	e.Settings = maps.Clone(s.settings)
	if e.Settings == nil {
		e.Settings = map[string]string{}
	}
}

// No final driver error, row, server text or user identifier is persisted.
func record(r *profile.Report, key, limit, observed string, err error) bool {
	if err != nil {
		reason := "live check did not complete"
		switch {
		case errors.Is(err, errValue), errors.Is(err, target.ErrReceipt), errors.Is(err, target.ErrIncomplete):
			reason = "observed result did not satisfy the contract"
		case errors.Is(err, errGuard):
			reason = "exclusive control session not confirmed"
		case errors.Is(err, context.DeadlineExceeded):
			reason = "deadline exceeded"
		}
		r.Record(key, profile.Unverified, limit, reason)
		c := r.Profile.Capabilities[key]
		c.Provenance = "tested"
		r.Profile.Capabilities[key] = c
		return false
	}
	r.Record(key, profile.Supported, limit, observed)
	return true
}
