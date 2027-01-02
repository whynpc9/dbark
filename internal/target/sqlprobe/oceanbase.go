//go:build oceanbase

package sqlprobe

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/obdriver"
	"github.com/whynpc9/dbark/internal/target/programs"
)

var OceanBaseDriver = profile.OceanBaseDriver

type oceanbase struct{ endpoint }

func OceanBase(ctx context.Context, o target.Options) (*profile.Report, bool, error) {
	e, err := parse(o.DSN, "oceanbase", o.CAFile)
	if err != nil {
		return nil, false, err
	}
	test, err := accounts(o, "oceanbase", e)
	if err != nil {
		return nil, false, err
	}
	test.dialect, test.mode = programs.OceanBase(obCode), "MYSQL"
	test.open = func(ctx context.Context, e endpoint) (*sql.Conn, error) {
		account := strings.TrimSuffix(e.user, "@"+e.tenant)
		d, err := mysql.NewConnector(oceanbase{e}.config(e.address, account))
		if err != nil {
			return nil, err
		}
		return lease(ctx, d, func(c *sql.Conn) error {
			if err := obdriver.Configure(ctx, c); err != nil {
				return err
			}
			return expect(ctx, c, "SELECT SUBSTRING_INDEX(CURRENT_USER(),'@',1),DATABASE()", account, account)
		})
	}
	return run(ctx, "oceanbase_mysql", OceanBaseDriver, oceanbase{e}, e.address, test, o.ValueBytes)
}

func obCode(err error) string {
	var e *mysql.MySQLError
	if errors.As(err, &e) {
		return strconv.Itoa(int(e.Number))
	}
	return ""
}

// v1.11.0 advertises CLIENT_LOCAL_FILES even with AllowAllFiles=false.
// No file or reader handler is registered. Only fixed prepared SQL is used.
func (o oceanbase) config(address, database string) *mysql.Config {
	c := obdriver.Config(address, o.user, o.password, database, o.tls)
	c.ReadTimeout, c.WriteTimeout = 15*time.Second, 15*time.Second
	return c
}

func (o oceanbase) connect(address string) (driver.Connector, error) {
	return mysql.NewConnector(o.config(address, sandbox))
}

func (o oceanbase) initialize(ctx context.Context, s *session) error {
	id, err := obdriver.Initialize(ctx, s.Conn, sandbox, o.tenant, sandbox)
	if err != nil {
		return err
	}
	s.version, s.mode, s.sid, s.scope, s.settings = id.Version, id.Mode, id.SID, id.Tenant, id.Settings
	return nil
}

func (oceanbase) guard(ctx context.Context, s *session, id int, op lockOp) (bool, error) {
	key := obdriver.Guard(s.scope, sandbox, id)
	q := [...]string{"SELECT GET_LOCK(?,0)", "SELECT RELEASE_LOCK(?)", "SELECT IS_USED_LOCK(?)=CONNECTION_ID()"}[op]
	var n int
	err := s.QueryRowContext(ctx, q, key).Scan(&n)
	if n != 0 && n != 1 {
		return false, errGuard
	}
	return n == 1, err
}

func (oceanbase) unique(err error) bool   { return obdriver.IsError(err, 1062) }
func (oceanbase) deadlock(err error) bool { return obdriver.IsError(err, 1213) }
func (oceanbase) warnings(*sql.Conn) (func(context.Context, *sql.Tx) error, error) {
	return func(ctx context.Context, tx *sql.Tx) error {
		return obdriver.Warnings(ctx, tx)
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
