//go:build oceanbase

package sqlprobe

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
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

var OceanBaseDriver = profile.Driver{
	Module: "github.com/go-sql-driver/mysql", Version: "v1.11.0",
	SHA256: "8dec3a0e7bf03757224eefc6131683193ee0c5547be60118ea43d1382caf7a41",
	Sum:    "h1:0dFnuu2mR7g+8Smo/rL18y1WnTLgVrHttzSahf20Gb4=",
}

type oceanbase struct{ endpoint }

func OceanBase(ctx context.Context, dsn, caFile string, n int) (*profile.Report, bool, error) {
	e, err := parse(dsn, "oceanbase", caFile)
	if err != nil {
		return nil, false, err
	}
	return run(ctx, "oceanbase_mysql", OceanBaseDriver, oceanbase{e}, e.address, n)
}

// v1.11.0 advertises CLIENT_LOCAL_FILES even with AllowAllFiles=false.
// No file or reader handler is registered. Only fixed prepared SQL is used.
func (o oceanbase) config(address string) *mysql.Config {
	c := mysql.NewConfig()
	c.Net, c.Addr, c.User, c.Passwd, c.DBName = "tcp", address, o.user, o.password, sandbox
	c.TLS = o.tls.Clone()
	c.Timeout, c.ReadTimeout, c.WriteTimeout = 5*time.Second, 15*time.Second, 15*time.Second
	c.Logger = log.New(io.Discard, "", 0)
	c.RejectReadOnly = true
	c.MaxAllowedPacket = 0 // read the server limit at connect time
	c.AllowAllFiles, c.AllowCleartextPasswords, c.AllowFallbackToPlaintext = false, false, false
	c.MultiStatements, c.InterpolateParams, c.ClientFoundRows, c.ParseTime = false, false, false, false
	return c
}

func (o oceanbase) connect(address string) (driver.Connector, error) {
	return mysql.NewConnector(o.config(address))
}

var obVersion = regexp.MustCompile(`^[0-9.]+-OceanBase(_CE)?-v[0-9.]+$`)

const sqlMode = "STRICT_ALL_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION"

func (o oceanbase) initialize(ctx context.Context, s *session) error {
	for _, stmt := range []string{
		"SET NAMES utf8mb4 COLLATE utf8mb4_bin", "SET SESSION ob_read_consistency='STRONG'",
		"SET SESSION transaction_isolation='READ-COMMITTED'", "SET SESSION time_zone='+00:00'",
		"SET SESSION sql_mode='" + sqlMode + "'", "SET SESSION ob_query_timeout=12000000",
		"SET SESSION ob_trx_timeout=30000000", "SET SESSION ob_trx_lock_timeout=2200000",
	} {
		if _, err := s.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	var version, login, db, mode, tenant, role, status, kind, compat string
	var valid int
	var maxPacket int64
	err := s.QueryRowContext(ctx, `SELECT /*+ READ_CONSISTENCY(STRONG) */ VERSION(),CONNECTION_ID(),DATABASE(),CURRENT_USER(),
		@@ob_compatibility_mode,@@max_allowed_packet,
		@@ob_read_consistency='STRONG' AND @@transaction_isolation='READ-COMMITTED'
		AND @@autocommit=1 AND @@transaction_read_only=0 AND @@read_only=0
		AND @@character_set_client='utf8mb4' AND @@character_set_connection='utf8mb4' AND @@character_set_results='utf8mb4'
		AND @@collation_connection='utf8mb4_bin' AND @@time_zone='+00:00' AND @@sql_mode=?
		AND @@ob_query_timeout=12000000 AND @@ob_trx_timeout=30000000 AND @@ob_trx_lock_timeout=2200000,
		TENANT_ID,TENANT_NAME,TENANT_ROLE,STATUS,TENANT_TYPE,COMPATIBILITY_MODE
		FROM oceanbase.DBA_OB_TENANTS WHERE (SELECT COUNT(*) FROM oceanbase.DBA_OB_TENANTS)=1`, sqlMode).
		Scan(&version, &s.sid, &db, &login, &mode, &maxPacket, &valid, &s.scope, &tenant, &role, &status, &kind, &compat)
	if err != nil {
		return err
	}
	if !obVersion.MatchString(version) || s.scope <= 1 || o.tenant != tenant || kind != "USER" ||
		strings.SplitN(login, "@", 2)[0] != sandbox || db != sandbox || compat != "MYSQL" || mode != "MYSQL" ||
		role != "PRIMARY" || status != "NORMAL" || valid != 1 || maxPacket <= 0 {
		return errSession
	}
	s.version, s.mode = version, mode
	s.settings = map[string]string{
		"tenant_id": strconv.FormatInt(s.scope, 10), "tenant_name_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(tenant))),
		"tenant_role": role, "tenant_type": kind, "tenant_status": status, "ob_read_consistency": "STRONG",
		"session_timezone": "+00:00", "encoding": "utf8mb4", "collation": "utf8mb4_bin", "isolation": "READ-COMMITTED",
		"sql_mode": sqlMode, "max_allowed_packet": strconv.FormatInt(maxPacket, 10),
		"driver":                 "native verified TLS, rejectReadOnly=true, MaxAllowedPacket=0, parseTime=false, clientFoundRows=false",
		"sql_options":            "interpolateParams=false, multiStatements=false, allowAllFiles=false, no local readers",
		"ob_trx_lock_timeout_us": "2200000", "load_data": "disabled", "external_loader": "disabled",
	}
	return nil
}

func (oceanbase) guard(ctx context.Context, s *session, id int, op lockOp) (bool, error) {
	key := fmt.Sprintf("dbark:%d:dbark_probe:%d", s.scope, id)
	q := [...]string{"SELECT GET_LOCK(?,0)", "SELECT RELEASE_LOCK(?)", "SELECT IS_USED_LOCK(?)=CONNECTION_ID()"}[op]
	var n int
	err := s.QueryRowContext(ctx, q, key).Scan(&n)
	if n != 0 && n != 1 {
		return false, errGuard
	}
	return n == 1, err
}

func isMySQLError(err error, code uint16) bool {
	var e *mysql.MySQLError
	return errors.As(err, &e) && e.Number == code
}

func (oceanbase) unique(err error) bool   { return isMySQLError(err, 1062) }
func (oceanbase) deadlock(err error) bool { return isMySQLError(err, 1213) }
func (oceanbase) warnings(*sql.Conn) (func(context.Context, *sql.Tx) error, error) {
	return func(ctx context.Context, tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, "SHOW COUNT(*) WARNINGS").Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return target.ErrIncomplete
		}
		return nil
	}, nil
}

func (oceanbase) queries() queries {
	return queries{
		warningSQL:  "INSERT INTO {table} (id, amount) VALUES (44, '1.123456789')",
		binaryParam: "?", binaryArg: func(b []byte) any { return b },
		empty: `SELECT (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE())
			+(SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema=DATABASE())
			+(SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema=DATABASE())
			+(SELECT COUNT(*) FROM information_schema.events WHERE event_schema=DATABASE())`,
		tableID: `SELECT DISTINCT t.TABLE_ID FROM oceanbase.DBA_OB_TABLE_LOCATIONS t JOIN information_schema.columns c
			ON t.DATABASE_NAME=c.table_schema AND t.TABLE_NAME=c.table_name
			WHERE t.DATABASE_NAME=DATABASE() AND t.TABLE_NAME=? AND c.column_name='id' AND c.data_type='int'
			AND c.is_nullable='NO' AND c.column_key='PRI' AND c.ordinal_position=1
			AND (SELECT COUNT(*) FROM information_schema.columns v WHERE v.table_schema=DATABASE() AND v.table_name=t.table_name)=1`,
		txnID: `SELECT SESSION_ID,TX_ID FROM oceanbase.GV$OB_TRANSACTION_SCHEDULERS WHERE SESSION_ID=CONNECTION_ID()
			AND STATE='EXPLICIT_ACTIVE' AND ISOLATION_LEVEL='READ COMMITTED'`,
		wait: `SELECT COUNT(*) FROM oceanbase.GV$OB_LOCKS WHERE TYPE='TR' AND LMODE='NONE' AND REQUEST='X'
			AND SESSION_ID=? AND ID2=? AND BLOCK=1`,
		active:     "SELECT COUNT(*) FROM oceanbase.GV$OB_TRANSACTION_SCHEDULERS WHERE SESSION_ID=? AND TX_ID=?",
		values:     "local_ts datetime(6),bits varbinary(64),guid binary(16),large_bin longblob,large_text longtext",
		readValues: "CAST(amount AS CHAR),txt,DATE_FORMAT(local_ts,'%Y-%m-%d %H:%i:%s.%f'),offset_minutes,HEX(bits),HEX(guid)",
		series: `WITH RECURSIVE seq(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM seq WHERE n<64)
			SELECT a.n*65+b.n+1 AS i FROM seq a CROSS JOIN seq b WHERE a.n*65+b.n<4097 ORDER BY i`,
		lockMethod: "GET_LOCK per tenant ID and database, two session keys verified with IS_USED_LOCK",
		waitView:   "GV$OB_LOCKS, TR request linked to holder session",
		route:      "direct user tenant, PRIMARY/NORMAL, SESSION ob_read_consistency=STRONG",
	}
}
