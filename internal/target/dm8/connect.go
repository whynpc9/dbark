//go:build dm8

// Package dm8 provides the tagged DM8 adapter for migration and probes.
package dm8

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"gitee.com/chunanyong/dm"
	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/dbtls"
	"github.com/whynpc9/dbark/internal/profile"
)

var Driver = profile.DM8Driver

var (
	testUser   = regexp.MustCompile(`^DBARK_PROBE(_[A-Z0-9]{1,16})?$`)
	errDSN     = errors.New("expected a disposable DM8 loopback URL")
	errSession = errors.New("unexpected DM8 session")
)

type endpoint struct {
	user, password, address string
	gateway                 *tls.Config
	// Only sessions that create programs set this. It records the warning
	// of an object created with compilation errors instead of disconnecting.
	compile *atomic.Bool
	// refused keeps the code of any other warning. The session is gone then,
	// and a test has to say why.
	refused *atomic.Int32
}

func parse(dsn, caFile string) (endpoint, error) {
	e, err := parseEndpoint(dsn, caFile)
	if err != nil {
		return endpoint{}, err
	}
	if !testUser.MatchString(e.user) {
		return endpoint{}, errDSN
	}
	return e, nil
}

func parseEndpoint(dsn, caFile string) (endpoint, error) {
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "dm" && u.Scheme != "dm+tls") || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User.Username() == "" {
		return endpoint{}, errDSN
	}
	host, err := netip.ParseAddrPort(u.Host)
	password, ok := u.User.Password()
	if err != nil || host.Addr() != netip.MustParseAddr("127.0.0.1") || host.Port() == 0 ||
		!ok || password == "" || strings.ContainsAny(password, "\x00\r\n") {
		return endpoint{}, errDSN
	}
	e := endpoint{user: u.User.Username(), password: password, address: host.String()}
	if u.Scheme == "dm+tls" {
		e.gateway, err = dbtls.Client(u.Hostname(), caFile)
		if err != nil {
			return endpoint{}, errDSN
		}
	} else if caFile != "" {
		return endpoint{}, errDSN
	}
	return e, nil
}

// v1.8.23 parses raw credentials before the last @ and the last ?. Do not
// forward user-supplied options or load address remaps from dm_svc.conf.
// switchTimes=1 is one attempt for a single host (zero skips the dial).
const options = "?autoCommit=true&maxRows=0&continueBatchOnError=false&batchAllowMaxErrors=0&batchType=1" +
	"&doSwitch=0&driverReconnect=false&switchTimes=1&switchInterval=0&rwSeparate=0&enRsCache=false" +
	"&logLevel=off&statEnable=false&dec2double=false&timeZone=0&rowPrefetch=8&socketTimeout=8&appName=dbark_probe&dialName=dbark_probe&svcConfPath="

func (e endpoint) pool() *sql.DB {
	db := sql.OpenDB(connector{e})
	db.SetMaxIdleConns(0) // never recycle a session with an ambiguous outcome
	db.SetMaxOpenConns(profile.DM8Connections)
	return db
}

type session struct {
	id int64
	settings
}

type settings struct {
	database                                                        string
	magic, permanent                                                int64
	version, mode, zone                                             string
	schema, compat, unicode, caseSensitive, page, ddlCommit, nowait int
	dateMode, timeMode                                              int
}

func inspect(ctx context.Context, c *sql.Conn, user string) (session, error) {
	var s session
	var login, schema, status, auto, readOnly string
	err := c.QueryRowContext(ctx, `SELECT SESSID(), USER, SYS_CONTEXT('USERENV','CURRENT_SCHEMA'),
		SYS_CONTEXT('USERENV','CURRENT_SCHEMAID'), BUILD_VERSION, STATUS$, MODE$, SESSIONTIMEZONE,
		SF_GET_UNICODE_FLAG(), SF_GET_CASE_SENSITIVE_FLAG(), PAGE(), SF_GET_PARA_VALUE(2,'COMPATIBLE_MODE'),
		SF_GET_PARA_VALUE(2,'DDL_AUTO_COMMIT'), SF_GET_PARA_VALUE(2,'NOWAIT_WHEN_UNIQUE_CONFLICT'),
		SF_GET_PARA_VALUE(2,'IFUN_DATETIME_MODE'), SF_GET_PARA_VALUE(2,'TIME_MODE'),
		S.AUTO_CMT, S.RDONLY, SYS_CONTEXT('USERENV','DB_NAME'), DB_MAGIC, PERMANENT_MAGIC
        FROM V$INSTANCE,V$SESSIONS S WHERE S.SESS_ID=SESSID() AND DSC_ROLE IS NULL`).
		Scan(&s.id, &login, &schema, &s.schema, &s.version, &status, &s.mode, &s.zone, &s.unicode,
			&s.caseSensitive, &s.page, &s.compat, &s.ddlCommit, &s.nowait, &s.dateMode, &s.timeMode,
			&auto, &readOnly, &s.database, &s.magic, &s.permanent)
	if err != nil {
		return s, err
	}
	s.version = strings.TrimSpace(s.version)
	if login != user || schema != user || s.schema <= 0 || s.schema > 536870911 || s.version == "" ||
		status != "OPEN" || s.mode != "NORMAL" || s.zone != "+00:00" || s.unicode != 1 ||
		s.compat != 0 || auto != "Y" || readOnly != "N" {
		return s, errSession
	}
	err = c.Raw(func(raw any) error {
		d, ok := raw.(*connection)
		if !ok || d.LoginWarningID != 0 {
			return errSession
		}
		return nil
	})
	return s, err
}

type sessions struct {
	guardMu   sync.Mutex
	db        *sql.DB
	endpoint  endpoint
	base      session
	control   *sql.Conn
	guarded   bool
	lostGuard atomic.Bool
}

type fixture struct {
	*sessions
	ledger, data, locks, values, fixed, variable string
	test                                         *programTest
}

func (f *sessions) pin(ctx context.Context, db *sql.DB) (*sql.Conn, int64, error) {
	if f.guarded {
		if err := f.checkGuard(ctx); err != nil {
			return nil, 0, err
		}
	}
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, 0, err
	}
	s, err := inspect(ctx, c, f.endpoint.user)
	if err == nil && (s.settings != f.base.settings || s.id == f.base.id) {
		err = errSession
	}
	if err != nil {
		c.Close()
		if errors.Is(err, errSession) {
			return nil, 0, errors.Join(artifact.ErrInvalid, err)
		}
		return nil, 0, err
	}
	return c, s.id, nil
}

func (s session) record(r *profile.Report) {
	e := &r.Profile.Environment
	e.ProductVersion, e.Mode = s.version, fmt.Sprintf("NORMAL, COMPATIBLE_MODE=%d", s.compat)
	e.Settings = map[string]string{
		"encoding": "UTF-8", "session_timezone": s.zone, "case_sensitive": fmt.Sprint(s.caseSensitive),
		"page_bytes": fmt.Sprint(s.page), "ddl_auto_commit": fmt.Sprint(s.ddlCommit),
		"nowait_when_unique_conflict": fmt.Sprint(s.nowait),
		"ifun_datetime_mode":          fmt.Sprint(s.dateMode), "time_mode": fmt.Sprint(s.timeMode),
		"connection": "single loopback endpoint, autoCommit=true outside BeginTx, read committed, UTC",
		"driver":     "8.1.4.200, rwSeparate=0, doSwitch=0, driverReconnect=false, switchTimes=1, enRsCache=false",
		"batch":      "batchType=1, continueBatchOnError=false, batchAllowMaxErrors=0, maxRows=0, rowPrefetch=8",
		"logging":    "logLevel=off, statEnable=false",
	}
}

func code(err error) int32 {
	var de *dm.DmError
	if errors.As(err, &de) {
		return de.ErrCode
	}
	return 0
}
