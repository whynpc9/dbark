//go:build oceanbase

// Package obdriver shares the measured wire and session contract between
// the disposable probe and the OceanBase MySQL migration adapter.
package obdriver

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
)

// The driver advertises CLIENT_LOCAL_FILES. Do not register a file or local
// reader, pass through DSN flags, enable text interpolation or load data.
func Config(address, user, password, database string, tc *tls.Config) *mysql.Config {
	c := mysql.NewConfig()
	c.Net, c.Addr, c.User, c.Passwd, c.DBName = "tcp", address, user, password, database
	c.TLS = tc.Clone()
	c.Timeout = 5 * time.Second
	c.Logger = log.New(io.Discard, "", 0)
	c.RejectReadOnly = true
	c.MaxAllowedPacket = 0
	c.AllowAllFiles, c.AllowCleartextPasswords, c.AllowFallbackToPlaintext = false, false, false
	c.MultiStatements, c.InterpolateParams, c.ClientFoundRows, c.ParseTime = false, false, false, false
	return c
}

type Identity struct {
	Version, Mode, Server string
	SID, Tenant, Database int64
	Settings              map[string]string
}

var version = regexp.MustCompile(`^[0-9.]+-OceanBase(_CE)?-v[0-9.]+$`)

const Strong = "SELECT /*+ READ_CONSISTENCY(STRONG) */ "

// Configure applies the session settings without reading any catalog.
func Configure(ctx context.Context, c *sql.Conn) error {
	// A full table verification can take much longer than the server's
	// default ten seconds. Keep waits for conflicting transactions short.
	for _, stmt := range []string{
		"SET NAMES utf8mb4 COLLATE utf8mb4_bin", "SET SESSION ob_read_consistency='STRONG'",
		"SET SESSION transaction_isolation='READ-COMMITTED'", "SET SESSION time_zone='+00:00'",
		"SET SESSION sql_mode='" + profile.OceanBaseMode + "'", "SET SESSION ob_query_timeout=86400000000",
		"SET SESSION ob_trx_timeout=86400000000", "SET SESSION ob_trx_lock_timeout=2200000",
	} {
		if _, err := c.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func Initialize(ctx context.Context, c *sql.Conn, user, tenant, database string) (Identity, error) {
	if err := Configure(ctx, c); err != nil {
		return Identity{}, err
	}
	var id Identity
	var login, db, name, role, status, kind, compat string
	var valid int
	var maxPacket int64
	err := c.QueryRowContext(ctx, Strong+`VERSION(),CONNECTION_ID(),DATABASE(),CURRENT_USER(),@@server_uuid,
		(SELECT OBJECT_ID FROM oceanbase.DBA_OBJECTS WHERE OWNER=DATABASE() AND OBJECT_TYPE='DATABASE' AND STATUS='VALID'),
		@@ob_compatibility_mode,@@max_allowed_packet,
		@@ob_read_consistency='STRONG' AND @@transaction_isolation='READ-COMMITTED'
		AND @@autocommit=1 AND @@transaction_read_only=0 AND @@read_only=0
		AND @@foreign_key_checks=1 AND @@unique_checks=1 AND @@lower_case_table_names=1
		AND @@sql_select_limit=9223372036854775807 AND @@collation_database='utf8mb4_bin'
		AND @@character_set_client='utf8mb4' AND @@character_set_connection='utf8mb4' AND @@character_set_results='utf8mb4'
		AND @@collation_connection='utf8mb4_bin' AND @@time_zone='+00:00' AND @@sql_mode=?
		AND @@ob_query_timeout=86400000000 AND @@ob_trx_timeout=86400000000 AND @@ob_trx_lock_timeout=2200000,
		TENANT_ID,TENANT_NAME,TENANT_ROLE,STATUS,TENANT_TYPE,COMPATIBILITY_MODE
		FROM oceanbase.DBA_OB_TENANTS WHERE (SELECT COUNT(*) FROM oceanbase.DBA_OB_TENANTS)=1`, profile.OceanBaseMode).
		Scan(&id.Version, &id.SID, &db, &login, &id.Server, &id.Database, &id.Mode, &maxPacket, &valid, &id.Tenant, &name, &role, &status, &kind, &compat)
	if err != nil {
		return Identity{}, err
	}
	if !version.MatchString(id.Version) || id.Server == "" || id.Database <= 0 || id.SID <= 0 || id.Tenant <= 1 || tenant != name || kind != "USER" ||
		strings.SplitN(login, "@", 2)[0] != user || db != database || compat != "MYSQL" || id.Mode != "MYSQL" ||
		role != "PRIMARY" || status != "NORMAL" || valid != 1 || maxPacket <= 0 {
		return Identity{}, errors.New("unexpected OceanBase session")
	}
	id.Settings = map[string]string{
		"tenant_id": strconv.FormatInt(id.Tenant, 10), "tenant_name_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(tenant))),
		"tenant_role": role, "tenant_type": kind, "tenant_status": status, "ob_read_consistency": "STRONG",
		"session_timezone": "+00:00", "encoding": "utf8mb4", "collation": "utf8mb4_bin", "isolation": "READ-COMMITTED",
		"sql_mode": profile.OceanBaseMode, "max_allowed_packet": strconv.FormatInt(maxPacket, 10),
		"driver":                 "native verified TLS, rejectReadOnly=true, MaxAllowedPacket=0, parseTime=false, clientFoundRows=false",
		"sql_options":            "interpolateParams=false, multiStatements=false, allowAllFiles=false, no local readers",
		"ob_trx_lock_timeout_us": "2200000", "ob_query_timeout_us": "86400000000", "ob_trx_timeout_us": "86400000000",
		"lower_case_table_names": "1", "load_data": "disabled", "external_loader": "disabled",
	}
	return id, nil
}

func Guard(tenant int64, database string, n int) string {
	// A lock name must also fit when the database name itself is 64 bytes.
	return fmt.Sprintf("dbark:%d:%x", n, sha256.Sum256([]byte(fmt.Sprintf("%d:%s", tenant, database))))[:64]
}

func IsError(err error, code uint16) bool {
	var e *mysql.MySQLError
	return errors.As(err, &e) && e.Number == code
}

func Warnings(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	var count int
	if err := q.QueryRowContext(ctx, "SHOW COUNT(*) WARNINGS").Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return target.ErrIncomplete
	}
	return nil
}
