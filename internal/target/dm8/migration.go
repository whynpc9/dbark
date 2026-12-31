//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"

	"gitee.com/chunanyong/dm"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

type migration struct {
	*sessions
	id    load.DestinationID
	owner load.Identity
}

// OpenDestination accepts only the verified gateway route. The destructive
// probe's direct connection and setup/cleanup paths are unavailable here.
func OpenDestination(ctx context.Context, c config.Target, report profile.Report) (load.Destination, error) {
	dsn, err := c.Resolve()
	if err != nil {
		return nil, err
	}
	e, err := parseEndpoint(dsn, c.CAFile)
	if err != nil || e.gateway == nil || e.user != c.Namespace || strings.ContainsAny(e.user, ":@?/\\%\x00\r\n") {
		return nil, artifact.ErrInvalid
	}
	switch strings.ToUpper(e.user) {
	case "SYS", "SYSDBA", "SYSAUDITOR", "SYSSSO", "SYSTEM":
		return nil, load.ErrConflict
	}
	env := report.Profile.Environment
	info, ok := debug.ReadBuildInfo()
	if !ok || !Driver.Linked(info) || dm.GetDriverVersion() != "8.1.4.200" ||
		env.Driver != Driver || env.OS != runtime.GOOS || env.Arch != runtime.GOARCH || env.Toolchain != runtime.Version() ||
		!report.Tested("tls_verify") || env.Settings["transport"] != "verified TLS gateway on loopback" {
		return nil, artifact.ErrInvalid
	}
	disabled := false
	for _, v := range info.Settings {
		if v.Key == "CGO_ENABLED" && v.Value == "0" {
			disabled = true
		}
	}
	if !disabled {
		return nil, artifact.ErrInvalid
	}
	db := e.pool()
	control, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	m := &migration{sessions: &sessions{db: db, endpoint: e, control: control}}
	if err := m.acquire(ctx, env); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

func (m *migration) acquire(ctx context.Context, env profile.Environment) error {
	s, err := inspect(ctx, m.control, m.endpoint.user)
	if err != nil {
		return err
	}
	var live profile.Report
	s.record(&live)
	if live.Profile.Environment.ProductVersion != env.ProductVersion || live.Profile.Environment.Mode != env.Mode ||
		s.database == "" {
		return artifact.ErrInvalid
	}
	for k, v := range live.Profile.Environment.Settings {
		if env.Settings[k] != v {
			return artifact.ErrInvalid
		}
	}
	m.base = s
	m.id.Namespace = m.endpoint.user
	m.id.TargetIdentity, err = artifact.Hash([]string{"dm8", s.database, fmt.Sprint(s.permanent), fmt.Sprint(s.magic)})
	if err != nil {
		return err
	}
	m.id.NamespaceKey, err = artifact.Hash([]string{m.id.TargetIdentity, m.id.Namespace, fmt.Sprint(s.schema)})
	if err != nil {
		return err
	}
	// Session locks survive implicit commits by DDL. Never release them
	// between checking for conflicts and creating the ownership row.
	for _, id := range []int{2 * s.schema, 2*s.schema + 1} {
		if lock(ctx, m.control, id, 0) != nil {
			return load.ErrConflict
		}
	}
	m.guarded = true
	if err := m.Check(ctx); err != nil {
		return err
	}
	if m.empty(ctx) != nil {
		return load.ErrConflict
	}
	return nil
}

func (m *migration) ID() load.DestinationID { return m.id }

// Reserve the controller connection for guard checks and state changes.
func (m *migration) MaxWorkers() int { return m.db.Stats().MaxOpenConnections - 1 }

func (m *migration) Close() error {
	// No idle connections are retained. Closing the pinned session releases
	// both locks even when an earlier DDL step failed.
	return errors.Join(m.control.Close(), m.db.Close())
}

func (m *migration) Check(ctx context.Context) error {
	if !m.guarded {
		return load.ErrGuard
	}
	return m.checkGuard(ctx)
}

// All five control tables share the session's verified, empty schema.
var controls = []string{
	`CREATE TABLE MIGRATION_JOBS (
        NAMESPACE_KEY VARCHAR(64) PRIMARY KEY, OWNER_RUN_ID VARCHAR(64) NOT NULL,
        PLAN_HASH VARCHAR(64) NOT NULL, CAPTURE_HASH VARCHAR(64) NOT NULL,
        TARGET_IDENTITY VARCHAR(64) NOT NULL, SOURCE_IDENTITY VARCHAR(64) NOT NULL,
        EPOCH_HASH VARCHAR(64) NOT NULL, PROFILE_ID VARCHAR(64) NOT NULL,
        MAPPING_VERSION VARCHAR(64) NOT NULL, ENCODING_VERSION VARCHAR(64) NOT NULL,
        WRITE_STRATEGY VARCHAR(32) NOT NULL, JOB_STATE VARCHAR(32) NOT NULL)`,
	`CREATE TABLE DDL_STEPS (
        RUN_ID VARCHAR(64) NOT NULL, STEP_ID VARCHAR(64) NOT NULL,
        EXPECTED_HASH VARCHAR(64) NOT NULL, STEP_STATE VARCHAR(16) NOT NULL,
        PHYSICAL_ID BIGINT, PRIMARY KEY (RUN_ID,STEP_ID))`,
	`CREATE TABLE TABLE_GENERATIONS (
        RUN_ID VARCHAR(64) NOT NULL, TABLE_ID VARCHAR(64) NOT NULL, GENERATION_NO INT NOT NULL,
        PHYSICAL_ID BIGINT NOT NULL, SHAPE_HASH VARCHAR(64) NOT NULL, LOAD_STATE VARCHAR(16) NOT NULL,
        PRIMARY KEY (RUN_ID,TABLE_ID,GENERATION_NO))`,
	`CREATE TABLE CHUNK_RECEIPTS (
        RUN_ID VARCHAR(64) NOT NULL, TABLE_ID VARCHAR(64) NOT NULL, GENERATION_NO INT NOT NULL,
        CHUNK_ID VARCHAR(64) NOT NULL, PHYSICAL_ID BIGINT NOT NULL, PLAN_HASH VARCHAR(64) NOT NULL,
        CAPTURE_HASH VARCHAR(64) NOT NULL, DESCRIPTOR_HASH VARCHAR(64) NOT NULL,
        COMPLETED INT DEFAULT 0 NOT NULL, ROW_QTY BIGINT, DATA_DIGEST VARCHAR(64),
        CLAIM_SID BIGINT NOT NULL, CLAIM_XID BIGINT NOT NULL, FINAL_SID BIGINT, FINAL_XID BIGINT,
        PRIMARY KEY (RUN_ID,TABLE_ID,GENERATION_NO,CHUNK_ID))`,
	`CREATE TABLE TABLE_RECEIPTS (
        RUN_ID VARCHAR(64) NOT NULL, TABLE_ID VARCHAR(64) NOT NULL, GENERATION_NO INT NOT NULL,
        PHYSICAL_ID BIGINT NOT NULL, CHUNK_QTY INT NOT NULL, ROW_QTY BIGINT NOT NULL,
        MANIFEST_HASH VARCHAR(64) NOT NULL, PRIMARY KEY (RUN_ID,TABLE_ID,GENERATION_NO))`,
}

func (m *migration) Bootstrap(ctx context.Context, id load.Identity) error {
	if id.DestinationID != m.id || m.owner.RunID != "" {
		return artifact.ErrInvalid
	}
	if err := m.Check(ctx); err != nil {
		return err
	}
	if m.empty(ctx) != nil {
		return load.ErrConflict
	}
	m.owner = id
	for i, ddl := range controls {
		if err := m.Check(ctx); err != nil {
			return err
		}
		if _, err := m.control.ExecContext(ctx, ddl); err != nil {
			return errors.Join(load.ErrUnknown, err)
		}
		if i == 0 {
			err := exactlyOne(m.control.ExecContext(ctx, `INSERT INTO MIGRATION_JOBS
                (NAMESPACE_KEY,OWNER_RUN_ID,PLAN_HASH,CAPTURE_HASH,TARGET_IDENTITY,SOURCE_IDENTITY,EPOCH_HASH,
                 PROFILE_ID,MAPPING_VERSION,ENCODING_VERSION,WRITE_STRATEGY,JOB_STATE)
                 VALUES (?,?,?,?,?,?,?,?,?,?,?,'PREPARING')`, id.NamespaceKey, id.RunID, id.PlanHash, id.CaptureHash,
				id.TargetIdentity, id.SourceIdentity, id.EpochHash, id.ProfileID, id.Rules, id.Encoding, id.Strategy))
			if err != nil {
				return errors.Join(load.ErrUnknown, err)
			}
		}
	}
	if err := exactlyOne(m.control.ExecContext(ctx, `UPDATE MIGRATION_JOBS SET JOB_STATE='LOADING'
        WHERE NAMESPACE_KEY=? AND OWNER_RUN_ID=? AND JOB_STATE='PREPARING'`, id.NamespaceKey, id.RunID)); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

func (m *migration) Create(ctx context.Context, entry plan.Entry, ddl string) (int64, error) {
	if err := m.Check(ctx); err != nil {
		return 0, err
	}
	run := m.owner.RunID
	if err := exactlyOne(m.control.ExecContext(ctx, `INSERT INTO DDL_STEPS
        (RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE) VALUES (?,?,?,'INTENT')`, run, entry.StableID, artifact.SHA256([]byte(ddl)))); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	if _, err := m.control.ExecContext(ctx, strings.TrimSuffix(ddl, ";\n")); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	physical, err := m.confirmTable(ctx, entry)
	if err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	tx, err := m.control.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	defer tx.Rollback()
	if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO TABLE_GENERATIONS
        (RUN_ID,TABLE_ID,GENERATION_NO,PHYSICAL_ID,SHAPE_HASH,LOAD_STATE) VALUES (?,?,1,?,?,'LOADING')`,
		run, entry.StableID, physical, entry.Fingerprint)); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='EXPECTED',PHYSICAL_ID=?
        WHERE RUN_ID=? AND STEP_ID=? AND STEP_STATE='INTENT'`, physical, run, entry.StableID)); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	return physical, nil
}

func (m *migration) confirmTable(ctx context.Context, o plan.Entry) (int64, error) {
	var id int64
	err := m.control.QueryRowContext(ctx, `SELECT OBJECT_ID FROM USER_OBJECTS WHERE OBJECT_NAME=? AND OBJECT_TYPE='TABLE'`, o.Name).Scan(&id)
	if err != nil || id <= 0 {
		return 0, errSession
	}
	rows, err := m.control.QueryContext(ctx, `SELECT COLUMN_NAME,DATA_TYPE,NULLABLE,CHAR_LENGTH,
        COALESCE(DATA_PRECISION,0),COALESCE(DATA_SCALE,0) FROM USER_TAB_COLUMNS WHERE TABLE_NAME=? ORDER BY COLUMN_ID`, o.Name)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for _, c := range o.Columns {
		var name, typ, nullable string
		var width, precision, scale int
		if !rows.Next() || rows.Scan(&name, &typ, &nullable, &width, &precision, &scale) != nil ||
			name != c.Name || (nullable == "Y") != c.Nullable {
			return 0, errSession
		}
		want := strings.ToUpper(c.Type)
		switch c.Type {
		case "tinyint":
			want = "SMALLINT"
		case "numeric", "decimal":
			want = "DECIMAL"
			if precision != c.Precision || scale != c.Scale {
				return 0, errSession
			}
		case "varchar", "nvarchar", "char", "nchar":
			want = strings.TrimPrefix(want, "N")
			length := c.MaxBytes
			if c.Type[0] == 'n' {
				length /= 2
			}
			if width != length {
				return 0, errSession
			}
		}
		if typ != want {
			return 0, errSession
		}
	}
	if rows.Next() || rows.Err() != nil || rows.Close() != nil {
		return 0, errSession
	}
	var count int
	var col string
	err = m.control.QueryRowContext(ctx, `SELECT COUNT(*),MAX(CC.COLUMN_NAME) FROM USER_CONSTRAINTS C
        JOIN USER_CONS_COLUMNS CC ON C.CONSTRAINT_NAME=CC.CONSTRAINT_NAME
        WHERE C.TABLE_NAME=? AND C.CONSTRAINT_TYPE='P'`, o.Name).Scan(&count, &col)
	if err != nil || count != 1 || col != o.PrimaryKey[0] {
		return 0, errSession
	}
	return id, nil
}
