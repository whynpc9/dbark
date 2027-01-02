//go:build kingbasees

package sqlprobe

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/kbdriver"
	"github.com/whynpc9/dbark/internal/target/programs"
)

var KingbaseDriver = profile.KingbaseDriver

type kingbase struct{ endpoint }

var kingbaseSession = []string{"SET TIME ZONE 'UTC'", "SET DateStyle='ISO, YMD'", "SET default_transaction_isolation='read committed'", "SET statement_timeout=12000"}

func Kingbase(ctx context.Context, o target.Options) (*profile.Report, bool, error) {
	e, err := parse(o.DSN, "kingbase", o.CAFile)
	if err != nil {
		return nil, false, err
	}
	if err := kbdriver.Environment(); err != nil {
		return nil, false, err
	}
	test, err := accounts(o, "kingbase", e)
	if err != nil {
		return nil, false, err
	}
	test.dialect, test.mode = programs.Kingbase(kbdriver.SQLState), "pg"
	test.open = func(ctx context.Context, e endpoint) (*sql.Conn, error) {
		d, err := kbdriver.Connect(e.address, e.user, sandbox, e.password, e.caFile, "dbark_probe")
		if err != nil {
			return nil, err
		}
		return lease(ctx, d, func(c *sql.Conn) error {
			for _, stmt := range append([]string{"SET search_path=" + e.user}, kingbaseSession...) {
				if _, err := c.ExecContext(ctx, stmt); err != nil {
					return err
				}
			}
			return expect(ctx, c, "SELECT current_user::text,current_schema::text", e.user, e.user)
		})
	}
	return run(ctx, "kingbasees", KingbaseDriver, kingbase{e}, e.address, test, o.ValueBytes)
}

func (k kingbase) connect(address string) (driver.Connector, error) {
	return kbdriver.Connect(address, sandbox, sandbox, k.password, k.caFile, "dbark_probe")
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
	for _, stmt := range append([]string{"SET search_path=dbark_probe"}, kingbaseSession...) {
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
		AND current_setting('DateStyle')='ISO, YMD' AND current_setting('TimeZone')='UTC' AND current_setting('statement_timeout')='12s'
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
	s.settings["date_style"] = "ISO, YMD"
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

func (kingbase) unique(err error) bool   { return kbdriver.SQLState(err) == "23505" }
func (kingbase) deadlock(err error) bool { return kbdriver.SQLState(err) == "40P01" }

func (kingbase) warnings(c *sql.Conn) (func(context.Context, *sql.Tx) error, error) {
	var warned atomic.Bool
	err := c.Raw(func(raw any) error { kbdriver.WatchWarnings(raw, &warned); return nil })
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

// This transactional probe also exercises the quoted identifier boundary.
// A server that truncates the suffix or changes the empty-string behavior
// cannot provide the evidence required for a basic migration.
func (kingbase) basic(ctx context.Context, s *session, r *profile.Report) error {
	tx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	name := "dbk_" + strings.ToLower(rand.Text()[:26]) + strings.Repeat("x", 33)
	if len(name) != 63 {
		return errValue
	}
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT current_setting('max_identifier_length')::int=63 AND system_identifier IS NOT NULL FROM pg_catalog.pg_control_system()`).Scan(&ok); err != nil || !ok {
		return errSession
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE "`+name+`" (id bigint PRIMARY KEY, n numeric(38,8), a smallint,b integer,active boolean,txt varchar(32))`); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO "`+name+`" VALUES($1,$2::numeric(38,8),$3,$4,$5,$6)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, v := range []struct {
		id, a, b int64
		n, txt   string
		flag     bool
	}{
		{-1 << 63, -1 << 15, -1 << 31, "-123456789012345678901234567890.12345678", "", true},
		{1<<63 - 1, 1<<15 - 1, 1<<31 - 1, "999999999999999999999999999999.99999999", "中文🧪  ", false},
	} {
		if _, err := stmt.ExecContext(ctx, v.id, v.n, v.a, v.b, v.flag, v.txt); err != nil {
			return err
		}
		var id, a, b int64
		var n, txt string
		var flag bool
		if err := tx.QueryRowContext(ctx, `SELECT id,n::text,a,b,active,txt FROM "`+name+`" WHERE id=$1 AND tableoid IN (SELECT oid FROM pg_class WHERE relname::text=$2)`, v.id, name).Scan(&id, &n, &a, &b, &flag, &txt); err != nil || id != v.id || n != v.n || a != v.a || b != v.b || flag != v.flag || txt != v.txt {
			return errValue
		}
	}
	if err := kingbaseTypes(ctx, tx); err != nil {
		return err
	}
	if err := kingbaseStructures(ctx, tx); err != nil {
		return err
	}
	if err := tx.Rollback(); err != nil {
		return err
	}
	r.Record("max_identifier_bytes", profile.Supported, "quoted identifiers only", "SHOW max_identifier_length and exact pg_class readback for a 63-byte name")
	r.VerifiedBytes("max_identifier_bytes", 63)
	r.Record("max_decimal_precision", profile.Supported, "tested bound, not the server maximum", "1000-digit numeric parameter and exact text readback")
	cap := r.Profile.Capabilities["max_decimal_precision"]
	cap.VerifiedCount = 1000
	r.Profile.Capabilities["max_decimal_precision"] = cap
	r.Record("kingbase_structure_v3", profile.Supported, "pg mode, immediate btree keys, NULLs distinct, stored integer expressions, positive noncycling sequences", "checked constraint violations, multiple NULLs, shared cached sequence defaults, nontransactional setval, generated values, cascading FK and joined view readback")
	r.Record("kingbase_types_v2", profile.Supported, "pg mode, ISO UTC, finite numeric and NaN, native JSONB formatting", "transactional typed bind and readback of 1000 digits, NaN, microseconds, 24:00, UUID, empty bytea, Unicode, JSON and JSONB with large numbers")
	return nil
}

func kingbaseTypes(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `CREATE TABLE dbk_typed_probe (amount numeric(1000,0),n numeric,local_ts timestamp(6),instant timestamptz(6),
		clock_time time(6),guid uuid,bin bytea,txt text,j json,jb jsonb)`); err != nil {
		return err
	}
	const raw = ` {"d":0,"d":9007199254740993.000,"b":1e3} `
	const normalized = `{"b": 1000, "d": 9007199254740993.000}`
	amount := strings.Repeat("9", 1000)
	const guid = "00112233445566778899aabbccddeeff"
	const txt = "中文🙂e\u0301  "
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO dbk_typed_probe VALUES($1::numeric(1000,0),$2::numeric,$3::timestamp(6),
		$4::timestamptz(6),$5::time(6),$6::uuid,decode($7,'hex'),$8,$9::json,$10::jsonb)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	if _, err = stmt.ExecContext(ctx, amount, "NaN", "2000-02-29 23:59:59.123456", "2000-03-01 00:01:02.000001+08", "24:00:00", guid, "", txt, raw, raw); err != nil {
		return err
	}
	var a, n, local, instant, clock, u, text, j, jb string
	var empty bool
	if err = tx.QueryRowContext(ctx, `SELECT amount::text,n::text,local_ts::text,instant::text,clock_time::text,encode(uuid_send(guid),'hex'),
		bin IS NOT NULL AND octet_length(bin)=0,txt,j::text,jb::text FROM dbk_typed_probe`).Scan(&a, &n, &local, &instant, &clock, &u, &empty, &text, &j, &jb); err != nil {
		return err
	}
	if a != amount || n != "NaN" || local != "2000-02-29 23:59:59.123456" || instant != "2000-02-29 16:01:02.000001+00" || clock != "24:00:00" || u != guid || !empty || text != txt || j != raw || jb != normalized {
		return errValue
	}
	return nil
}

// Every allocation here uses a disposable sequence in the isolated probe.
// The migration itself never calls nextval to discover or verify a position.
func kingbaseStructures(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		"CREATE SEQUENCE dbk_s AS integer INCREMENT 3 MINVALUE 2 MAXVALUE 2000 START 5 CACHE 4 NO CYCLE",
		"CREATE TABLE dbk_p(id int PRIMARY KEY DEFAULT nextval('dbk_s'), a int UNIQUE, b int DEFAULT 7 CHECK(b>0), c int GENERATED ALWAYS AS (b+2) STORED)",
		"CREATE INDEX dbk_idx ON dbk_p(b DESC,id)",
		"CREATE TABLE dbk_c(id int PRIMARY KEY DEFAULT nextval('dbk_s'), ref int REFERENCES dbk_p(id) ON DELETE CASCADE)",
		"CREATE VIEW dbk_v AS SELECT p.id,c.id AS child,p.c FROM dbk_p p JOIN dbk_c c ON c.ref=p.id",
		"INSERT INTO dbk_p(a) VALUES(NULL),(NULL),(9)",
		"INSERT INTO dbk_c(ref) VALUES(5)",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	var ok bool
	if err := tx.QueryRowContext(ctx, "SELECT count(*)=1 AND bool_and(id=5 AND child=14 AND c=9) FROM dbk_v").Scan(&ok); err != nil || !ok {
		return errValue
	}
	for _, test := range []struct{ stmt, state string }{
		{"INSERT INTO dbk_p(id) VALUES(5)", "23505"},
		{"INSERT INTO dbk_p(id,a) VALUES(20,9)", "23505"},
		{"INSERT INTO dbk_p(id,b) VALUES(20,0)", "23514"},
		{"INSERT INTO dbk_c(id,ref) VALUES(20,42)", "23503"},
	} {
		if _, err := tx.ExecContext(ctx, "SAVEPOINT dbk_try"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, test.stmt); err == nil || kbdriver.SQLState(err) != test.state {
			return errValue
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO dbk_try"); err != nil {
			return err
		}
	}
	for _, stmt := range []string{"DELETE FROM dbk_p WHERE id=5", "SAVEPOINT dbk_restart", "SELECT setval('dbk_s',35,false)", "ROLLBACK TO dbk_restart"} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT last_value=35 AND NOT is_called AND NOT EXISTS(SELECT 1 FROM dbk_c) FROM dbk_s").Scan(&ok); err != nil || !ok {
		return errValue
	}
	return nil
}
